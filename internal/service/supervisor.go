package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/access"
	"github.com/dmdhrumilmistry/setu/internal/audit"
	"github.com/dmdhrumilmistry/setu/internal/control"
	"github.com/dmdhrumilmistry/setu/internal/daemon"
	"github.com/dmdhrumilmistry/setu/internal/history"
	"github.com/dmdhrumilmistry/setu/internal/host"
	"github.com/dmdhrumilmistry/setu/internal/nostr"
	"github.com/dmdhrumilmistry/setu/internal/notify"
	"github.com/dmdhrumilmistry/setu/internal/policy"
	"github.com/dmdhrumilmistry/setu/internal/secure"
)

const (
	pollInterval      = 2 * time.Second  // config file change detection
	reconcileInterval = 10 * time.Second // policy, expiry and audit retry, even without config changes
	minBackoff        = time.Second
	maxBackoff        = time.Minute
	stableRun         = time.Minute // a run this long resets the backoff
)

// Supervisor serves every active profile in one directory.
type Supervisor struct {
	Dir     string
	Version string
	// Release is this binary's release version (v1.4.0), for automatic
	// updates; anything else (a development build) is never auto-updated.
	Release string
	Log     *log.Logger

	running  map[string]*runner
	audit    *audit.Logger
	auditFP  string
	auditErr error
	cfg      *Config // the last configuration that could be read

	logged, seen map[string]bool // problem messages: already logged / seen this round

	notify     func(title, body string)       // desktop notifications (nil: none available)
	hostHook   func(*host.Config)             // tests: adjust each session's config
	loadPolicy func() (*policy.Policy, error) // tests: replaces policy.Load
	every      time.Duration                  // tests: replaces reconcileInterval

	upd updater

	// shares is a copy of running for the control socket, which reads it
	// from other goroutines; it is replaced whenever running changes.
	shares atomic.Pointer[map[string]*runner]
	events func(history.Event) // connection history (nil: none)
	// key is the host key in use; the control socket reports its public half.
	key atomic.Pointer[nostr.HostKey]
}

type runner struct {
	fp      string
	cancel  context.CancelFunc
	done    chan struct{}
	session atomic.Pointer[host.Session] // the running share, between restarts
}

// idle reports whether the profile's share has nobody to interrupt.
func (r *runner) idle() bool {
	s := r.session.Load()
	return s == nil || s.Idle()
}

// Run serves profiles until ctx ends. It holds the directory's lock, so only
// one supervisor serves a set of keys at a time.
func (sv *Supervisor) Run(ctx context.Context) error {
	if sv.Log == nil {
		sv.Log = log.New(os.Stderr, "", log.LstdFlags)
	}
	if err := EnsureDir(sv.Dir); err != nil {
		return err
	}
	release, err := acquireLock(LockPath(sv.Dir))
	if err != nil {
		return err
	}
	defer release()
	sv.running, sv.logged = map[string]*runner{}, map[string]bool{}
	if sv.notify == nil {
		if f := notify.Desktop(); f != nil {
			sv.notify = f
		}
	}
	sv.Log.Printf("setu service %s started (pid %d), config %s", sv.Version, os.Getpid(), ConfigPath(sv.Dir))
	sv.upd.start(sv)

	// Before the control socket answers, so whoever asks for the key gets it.
	if err := sv.loadHostKey(); err != nil {
		sv.Log.Printf("host key: %v", err)
	}

	// Connection history and the control socket feed `setu dashboard`.
	// Neither is needed to serve, so a failure is logged, not fatal.
	hctx, hcancel := context.WithCancel(context.Background())
	var hdone <-chan struct{}
	sv.events, hdone = history.Open(sv.Dir).Writer(hctx, sv.Log.Printf)
	defer func() { hcancel(); <-hdone }()
	if ln, err := control.Listen(sv.Dir); err != nil {
		sv.Log.Printf("dashboard control socket unavailable: %v", err)
	} else {
		cctx, ccancel := context.WithCancel(ctx)
		defer ccancel()
		go control.Serve(cctx, ln, sv, sv.Log.Printf)
	}

	var lastStat string
	lastReconcile := time.Time{}
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		st := statKey(ConfigPath(sv.Dir)) + " " + statKey(HostKeyPath(sv.Dir))
		if st != lastStat || time.Since(lastReconcile) >= sv.interval() {
			lastStat, lastReconcile = st, time.Now()
			sv.reconcile(ctx)
		}
		restart := sv.upd.tick(ctx, sv)
		select {
		case <-ctx.Done():
		case <-tick.C:
			if !restart {
				continue
			}
		}
		sv.stopAll()
		if err := sv.audit.Shutdown(context.Background()); err != nil {
			sv.Log.Printf("audit flush: %v", err)
		}
		if ctx.Err() == nil && restart {
			sv.Log.Printf("setu service restarting into the updated binary (nobody was connected)")
			return ErrUpdated
		}
		sv.Log.Printf("setu service stopped")
		return nil
	}
}

func (sv *Supervisor) interval() time.Duration {
	if sv.every > 0 {
		return sv.every
	}
	return reconcileInterval
}

func statKey(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d/%d", st.Size(), st.ModTime().UnixNano())
}

// reconcile makes the running set match the configuration.
func (sv *Supervisor) reconcile(ctx context.Context) {
	sv.seen = map[string]bool{}
	defer func() {
		// Forget problems that went away, so they are logged if they recur.
		for m := range sv.logged {
			if !sv.seen[m] {
				delete(sv.logged, m)
			}
		}
	}()
	cfg, err := Load(ConfigPath(sv.Dir))
	if err != nil {
		// The shares keep running on the last good configuration, but the
		// managed policy and key expiry still apply to them below: a user
		// must not be able to escape the policy by breaking the file.
		sv.logOnce("config error (keeping current shares): %v", err)
		cfg = sv.cfg
	} else {
		sv.cfg = cfg
	}
	if cfg != nil {
		sv.upd.autoPref = cfg.AutoUpdate == nil || *cfg.AutoUpdate
	}

	// The managed (MDM) policy is re-read on every pass, so a policy pushed
	// to the device applies within seconds. An unreadable policy, or one
	// that disables the service, stops everything (fail closed).
	loadPolicy := sv.loadPolicy
	if loadPolicy == nil {
		loadPolicy = policy.Load
	}
	pol, err := loadPolicy()
	if err == nil {
		sv.upd.pol = pol
		err = pol.CheckService()
	}
	if err != nil {
		sv.stopAll()
		sv.auditFP = ""
		sv.logOnce("not serving any profile: %v", err)
		return
	}
	if cfg == nil {
		return // nothing was ever served
	}
	auditCfg, ignored := pol.AuditConfig(cfg.Audit)
	if ignored != nil {
		auditCfg, _ = pol.AuditConfig(audit.Config{}) // the policy's collector wins
	}

	// A changed audit configuration restarts everything, so no session is
	// split across two pipelines. An enabled but unusable audit pipeline
	// fails closed: nothing is served until it works.
	if fp := fingerprint([]any{auditCfg, pol.Hash()}); fp != sv.auditFP || sv.auditErr != nil {
		sv.stopAll()
		_ = sv.audit.Shutdown(context.Background())
		sv.audit, sv.auditErr = audit.New(ctx, auditCfg, audit.Options{Version: sv.Version, Logf: sv.Log.Printf, Attributes: pol.AuditAttributes()})
		sv.auditFP = fp
		if ignored != nil {
			sv.Log.Printf("using the managed policy's audit settings instead of the service's own: %v", ignored)
		}
		switch {
		case sv.auditErr != nil:
			sv.logOnce("audit unavailable, not serving any profile until it works (retrying): %v", sv.auditErr)
			return
		case auditCfg.Enabled():
			sv.Log.Printf("audit: exporting to %s", auditCfg.Endpoint)
		}
		if pol.Managed() {
			sv.Log.Printf("managed policy %s (hash %s) in force", pol.Source(), pol.Hash())
		}
	}

	// A key that cannot be read stops new shares, not running ones; it is
	// tried again on every pass.
	if err := sv.loadHostKey(); err != nil {
		if sv.key.Load() == nil {
			sv.logOnce("not serving any profile: %v", err)
			return
		}
		sv.logOnce("still using the host key read earlier: %v", err)
	}
	key := sv.key.Load()

	now := time.Now()
	desired := map[string]string{}
	for _, name := range cfg.Names() {
		p := cfg.Profiles[name]
		if !p.Active(now) {
			continue
		}
		if err := p.Validate(); err != nil {
			sv.logOnce("profile %s: %v (not served)", name, err)
			continue
		}
		if err := p.CheckPolicy(pol, now); err != nil {
			sv.logOnce("profile %s: %v (not served)", name, err)
			continue
		}
		desired[name] = fingerprint([]any{p, pol.Hash(), key.Public()})
	}
	for name, r := range sv.running {
		if fp, ok := desired[name]; !ok || fp != r.fp {
			sv.Log.Printf("profile %s: stopping (removed, disabled, expired or changed)", name)
			r.stop()
			delete(sv.running, name)
		}
	}
	defer sv.publish()
	for name, fp := range desired {
		if _, ok := sv.running[name]; ok {
			continue
		}
		rctx, cancel := context.WithCancel(ctx)
		r := &runner{fp: fp, cancel: cancel, done: make(chan struct{})}
		sv.running[name] = r
		go func(name string, p *Profile, al *audit.Logger) {
			defer close(r.done)
			sv.serve(rctx, r, name, p, al, pol, key)
		}(name, cfg.Profiles[name], sv.audit)
	}
}

// logOnce logs a problem the first time it is seen, not on every pass.
func (sv *Supervisor) logOnce(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	sv.seen[msg] = true
	if !sv.logged[msg] {
		sv.logged[msg] = true
		sv.Log.Print(msg)
	}
}

func (r *runner) stop() {
	r.cancel()
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
	}
}

func (sv *Supervisor) stopAll() {
	var wg sync.WaitGroup
	for name, r := range sv.running {
		wg.Add(1)
		go func(r *runner) {
			defer wg.Done()
			r.stop()
		}(r)
		delete(sv.running, name)
	}
	wg.Wait()
	sv.publish()
}

// publish makes the current set of runners visible to the control socket.
func (sv *Supervisor) publish() {
	m := make(map[string]*runner, len(sv.running))
	for name, r := range sv.running {
		m[name] = r
	}
	sv.shares.Store(&m)
}

// Shares reports every running profile's share (control.Handler).
func (sv *Supervisor) Shares() []host.Status {
	out := []host.Status{}
	m := sv.shares.Load()
	if m == nil {
		return out
	}
	for _, r := range *m {
		if s := r.session.Load(); s != nil {
			out = append(out, s.Status())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Profile < out[j].Profile })
	return out
}

// HostKey is the public half of the key the running profiles prove
// themselves with (control.HostKeyer).
func (sv *Supervisor) HostKey() string {
	if k := sv.key.Load(); k != nil {
		return k.Public()
	}
	return ""
}

// loadHostKey reads the host key, creating it the first time.
func (sv *Supervisor) loadHostKey() error {
	k, err := LoadHostKey(sv.Dir)
	if err != nil {
		return err
	}
	if old := sv.key.Swap(k); old != nil && old.Public() != k.Public() {
		sv.Log.Printf("%s changed: links given out before no longer work", HostKeyPath(sv.Dir))
	}
	return nil
}

// Session returns the running share of a profile (control.Handler).
func (sv *Supervisor) Session(profile string) (*host.Session, error) {
	m := sv.shares.Load()
	if m != nil && (*m)[profile] != nil {
		if s := (*m)[profile].session.Load(); s != nil {
			return s, nil
		}
	}
	return nil, fmt.Errorf("profile %q is not being served", profile)
}

// serve runs one profile's command, restarting it with backoff whenever it
// exits, until ctx ends or the keys expire.
func (sv *Supervisor) serve(ctx context.Context, r *runner, name string, p *Profile, al *audit.Logger, pol *policy.Policy, key *nostr.HostKey) {
	if !p.ExpiresAt.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, p.ExpiresAt)
		defer cancel()
	}
	out := &prefixWriter{l: sv.Log, prefix: name + ": "}
	backoff := minBackoff
	for {
		cfg, err := hostConfig(name, p, pol, key)
		if err != nil {
			sv.Log.Printf("profile %s: %v", name, err)
			return
		}
		cfg.Audit, cfg.Log = al, out
		if !p.NoNotify {
			cfg.Notify = sv.notify
		}
		store := &deviceStore{dir: sv.Dir, profile: name, logf: out.printf, now: time.Now, pol: pol, idle: pol.DeviceIdle(time.Duration(p.DeviceIdle)), password: p.Password}
		cfg.Devices = store
		// Block and allow lists live in their own file, read when it
		// changes, so editing them never restarts a profile.
		cfg.Access = access.NewChecker(access.Path(sv.Dir), name).Check
		if ev := sv.events; ev != nil {
			src := "profile:" + name
			cfg.Events = func(e history.Event) { e.Source = src; ev(e) }
		}
		if p.RequireDevice {
			cfg.Pairing = store
		}
		if sv.hostHook != nil {
			sv.hostHook(&cfg)
		}
		start := time.Now()
		s, err := host.New(cfg)
		if err == nil {
			r.session.Store(s)
			sv.Log.Printf("profile %s: serving %q", name, p.Label())
			var code int
			code, err = s.Run(ctx)
			r.session.Store(nil) // nothing left to show or interrupt
			if err == nil {
				sv.Log.Printf("profile %s: command exited with code %d", name, code)
			}
		}
		if err != nil {
			sv.Log.Printf("profile %s: %v", name, err)
		}
		if ctx.Err() != nil {
			if !p.ExpiresAt.IsZero() && !time.Now().Before(p.ExpiresAt) {
				sv.Log.Printf("profile %s: keys expired; rotate them with `setu service rotate %s`", name, name)
			}
			return
		}
		if time.Since(start) >= stableRun {
			backoff = minBackoff
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func hostConfig(name string, p *Profile, pol *policy.Policy, key *nostr.HostKey) (host.Config, error) {
	relays, err := pol.Relays(p.Relays)
	if err != nil {
		return host.Config{}, err
	}
	if len(relays) == 0 {
		relays = p.relays()
	}
	cfg := host.Config{
		Command:           p.Command,
		Dir:               p.Dir,
		Profile:           name,
		Relays:            relays,
		HostKey:           key,
		ICE:               p.ICE(),
		PasswordVerifier:  p.Password,
		PasswordEveryJoin: p.PasswordEveryJoin,
		RequireDevice:     p.RequireDevice,
		MaxClients:        p.MaxClients,
	}
	cfg.RecordDir = p.RecordDir
	if pol != nil && pol.PasswordEveryJoin && p.Password != nil {
		cfg.PasswordEveryJoin = true
	}
	if cfg.IdleTimeout, err = pol.IdleTimeout(time.Duration(p.IdleTimeout), false); err != nil {
		return host.Config{}, err
	}
	if !p.NoUpload && pol.FileTransferAllowed() {
		if cfg.UploadDir, err = host.DefaultUploadDir(); err != nil {
			return host.Config{}, err
		}
	}
	if d := p.Desktop; d != nil {
		cfg.Command = nil
		cfg.Desktop = &host.DesktopConfig{FPS: d.FPS, Display: d.Display, X11Display: d.X11Display, XAuthority: d.XAuthority,
			// Like uploads, a policy that forbids sound turns it off
			// rather than stopping the desktop.
			Audio: d.Audio && pol.AudioAllowed()}
	}
	if p.ControlKey != "" {
		cs, err := secure.ParseSecret(p.ControlKey)
		if err != nil {
			return host.Config{}, err
		}
		cfg.ControlSecret = &cs
	}
	if p.ViewKey != "" {
		vs, err := secure.ParseSecret(p.ViewKey)
		if err != nil {
			return host.Config{}, err
		}
		cfg.ViewSecret = &vs
	}
	for _, person := range p.People() {
		k := p.PersonalKeys[person]
		s, err := secure.ParseSecret(k.Key)
		if err != nil {
			return host.Config{}, err
		}
		cfg.Keys = append(cfg.Keys, host.Key{Name: person, Role: k.Role, Secret: s})
	}
	return cfg, nil
}

// prefixWriter turns host log output into timestamped, per-profile lines.
type prefixWriter struct {
	l      *log.Logger
	prefix string
}

func (w *prefixWriter) printf(format string, args ...any) {
	w.l.Printf(w.prefix+format, args...)
}

func (w *prefixWriter) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\r\n"), "\n") {
		if line = strings.TrimRight(line, "\r"); line != "" {
			w.l.Print(w.prefix + line)
		}
	}
	return len(b), nil
}

// acquireLock creates a pid file, replacing one left by a dead process.
func acquireLock(path string) (release func(), err error) {
	// Two services starting together must not both take over a stale file.
	unlock, err := lockFile(path + ".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	for range 2 {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, werr := fmt.Fprintf(f, "%d\n", os.Getpid())
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				os.Remove(path)
				return nil, werr
			}
			return func() { os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if pid, ok := RunningPID(path); ok {
			return nil, fmt.Errorf("setu service is already running (pid %d)", pid)
		}
		os.Remove(path) // stale
	}
	return nil, errors.New("could not acquire the service lock")
}

// RunningPID reports the pid of a live supervisor holding the lock file.
func RunningPID(lockPath string) (int, bool) {
	b, err := os.ReadFile(lockPath)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, daemon.Alive(pid)
}

// OpenLog opens the service log for appending, rotating it once it exceeds
// 10 MiB (one previous file is kept as service.log.1).
func OpenLog(path string) (*os.File, error) {
	if st, err := os.Stat(path); err == nil && st.Size() > 10<<20 {
		_ = os.Rename(path, path+".1")
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}
