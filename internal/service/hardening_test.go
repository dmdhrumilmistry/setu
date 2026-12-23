package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/audit"
	"github.com/dmdhrumilmistry/setu/internal/host"
	"github.com/dmdhrumilmistry/setu/internal/nostr/relaytest"
	"github.com/dmdhrumilmistry/setu/internal/policy"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/secure"
)

func sharedProfile(t *testing.T) *Profile {
	t.Helper()
	p := &Profile{Command: echoCommand(), Enabled: true, MaxClients: 1}
	if err := p.NewKeys(true, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	return p
}

// Two commands changing the configuration at once must not undo each other:
// one of the changes may have revoked a key.
func TestSaveRefusesLostUpdate(t *testing.T) {
	path := ConfigPath(t.TempDir())
	if err := Save(path, &Config{Profiles: map[string]*Profile{"a": sharedProfile(t)}}); err != nil {
		t.Fatal(err)
	}
	one, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	two, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := one.Profiles["a"].Rotate(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, one); err != nil {
		t.Fatal(err)
	}
	two.Profiles["a"].MaxClients = 5
	if err := Save(path, two); !errors.Is(err, ErrChanged) {
		t.Fatalf("a save based on the old file: %v, want ErrChanged", err)
	}
	// The one that saved may go on saving.
	one.Profiles["a"].MaxClients = 2
	if err := Save(path, one); err != nil {
		t.Fatal(err)
	}
	now, err := Load(path)
	if err != nil || now.Profiles["a"].ControlKey != one.Profiles["a"].ControlKey || now.Profiles["a"].MaxClients != 2 {
		t.Fatalf("the rotation was lost (%v)", err)
	}
	// A file created meanwhile is a change too.
	fresh := ConfigPath(t.TempDir())
	empty, err := Load(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(fresh, &Config{Profiles: map[string]*Profile{}}); err != nil {
		t.Fatal(err)
	}
	if err := Save(fresh, empty); !errors.Is(err, ErrChanged) {
		t.Fatalf("overwrote a file created meanwhile: %v", err)
	}
}

func TestUpdateProfileConcurrently(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{Profiles: map[string]*Profile{}}
	const n = 6
	for i := range n {
		cfg.Profiles[fmt.Sprintf("p%d", i)] = sharedProfile(t)
	}
	if err := Save(ConfigPath(dir), cfg); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := updateProfile(dir, nil, fmt.Sprintf("p%d", i), func(p *Profile, _ time.Time) error {
				p.MaxClients = 10 + i
				return nil
			}); err != nil {
				t.Errorf("p%d: %v", i, err)
			}
		})
	}
	wg.Wait()
	got, err := Load(ConfigPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if m := got.Profiles[fmt.Sprintf("p%d", i)].MaxClients; m != 10+i {
			t.Errorf("p%d: the change was lost (max clients %d)", i, m)
		}
	}
}

// savePassword gives d's profile a password, as the CLI does: the profile
// first, then the devices that proved the one before.
func savePassword(t *testing.T, d *deviceStore, password string) *secure.PasswordVerifier {
	t.Helper()
	v, err := secure.NewPasswordVerifier(password)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(ConfigPath(d.dir))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Profiles[d.profile]
	if p == nil {
		p = sharedProfile(t)
		cfg.Profiles[d.profile] = p
	}
	p.Password = v
	if err := Save(ConfigPath(d.dir), cfg); err != nil {
		t.Fatal(err)
	}
	if err := UpdateDevices(d.dir, func(st *DeviceState) error {
		st.Profile(d.profile).Forget("", HowPassword)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return v
}

// The running host goes on for a moment after a password change, and must
// not remember a device that proved the old password then.
func TestDevicesForgottenWithTheirPassword(t *testing.T) {
	const phone, tablet = "aaaa-bbbb-cccc-dddd-eeee", "1111-2222-3333-4444-5555"
	ctl, view := Binding("", proto.RoleControl), Binding("", proto.RoleView)

	d, _ := newStore(t, nil)
	d.password = savePassword(t, d, "old password")
	if err := d.Remember(phone, ctl, audit.Client{}); err != nil {
		t.Fatal(err)
	}
	if !d.Known(phone, ctl) || d.Known(phone, view) || !d.KnownAny(phone) || d.KnownAny(tablet) {
		t.Fatal("the device was not remembered for its link only")
	}
	changed := savePassword(t, d, "new password")
	if d.KnownAny(phone) {
		t.Error("a device that proved the old password is still known")
	}
	if err := d.Remember(phone, ctl, audit.Client{}); err == nil || d.KnownAny(phone) {
		t.Errorf("a device that proved the old password was remembered after the change (%v)", err)
	}
	after := &deviceStore{dir: d.dir, profile: d.profile, logf: t.Logf, now: d.now, password: changed}
	if err := after.Remember(phone, ctl, audit.Client{}); err != nil || !after.Known(phone, ctl) {
		t.Errorf("a device that proved the new password was not remembered (%v)", err)
	}

	// setu 0.6 refuses fields it does not know, and rolling back is supported.
	b, err := os.ReadFile(DevicesPath(d.dir))
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Profiles map[string]struct{ Devices map[string]map[string]any }
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for k := range raw.Profiles[d.profile].Devices[phone] {
		if !slices.Contains([]string{"name", "binding", "how", "added", "last_seen"}, k) {
			t.Errorf("devices.json has a field %q that setu 0.6 refuses", k)
		}
	}
}

// Lowering MaxDevicesPerProfile applies to devices already known.
func TestDeviceLimitLowered(t *testing.T) {
	d, _ := newStore(t, nil)
	ctl := Binding("", proto.RoleControl)
	start := d.now()
	fps := []string{"aaaa-bbbb-cccc-dddd-0001", "aaaa-bbbb-cccc-dddd-0002", "aaaa-bbbb-cccc-dddd-0003"}
	if err := UpdateDevices(d.dir, func(st *DeviceState) error {
		for i, fp := range fps {
			st.Profile(d.profile).Devices[fp] = &Device{Binding: ctl, How: HowManual, Added: start.Add(time.Duration(i) * time.Minute)}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.pol = &policy.Policy{MaxDevicesPerProfile: 2}
	for i, fp := range fps {
		if got, want := d.Known(fp, ctl), i < 2; got != want {
			t.Errorf("device %d: admitted=%v, want %v", i+1, got, want)
		}
	}
}

func TestLoadHostKey(t *testing.T) {
	dir := t.TempDir()
	keys := make([]string, 8)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Go(func() {
			k, err := LoadHostKey(dir)
			if err != nil {
				t.Error(err)
				return
			}
			keys[i] = k.Public()
		})
	}
	wg.Wait()
	for _, k := range keys {
		if k == "" || k != keys[0] {
			t.Fatalf("different keys: %v", keys)
		}
	}
	if err := checkPrivate(HostKeyPath(dir)); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(HostKeyPath(dir), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHostKey(dir); err == nil {
		t.Error("a damaged host key was accepted")
	}
}

// Breaking config.json must not be a way around the managed policy: the
// shares keep running, and so do the checks on them.
func TestSupervisorPolicyWithBrokenConfig(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	dir := t.TempDir()
	p := sharedProfile(t)
	p.Relays = []string{r.URL()}
	if err := Save(ConfigPath(dir), &Config{Profiles: map[string]*Profile{"echo": p}}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	pol := &policy.Policy{}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	logs := &syncBuf{}
	sv := &Supervisor{Dir: dir, Version: "test", Log: log.New(logs, "", 0), every: 200 * time.Millisecond,
		hostHook: func(c *host.Config) { c.ICE = []proto.ICEServer{} },
		loadPolicy: func() (*policy.Policy, error) {
			mu.Lock()
			defer mu.Unlock()
			return pol, nil
		}}
	done := make(chan error, 1)
	go func() { done <- sv.Run(ctx) }()
	defer func() { cancel(); <-done }()
	waitLog := func(want string) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !strings.Contains(logs.String(), want); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("log never showed %q:\n%s", want, logs.String())
			}
		}
	}
	waitLog("profile echo: serving")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitLog("config error")
	if err := dialAndEcho(ctx, t, p.ControlKey, r.URL(), "", "still"); err != nil {
		t.Fatalf("the share stopped because the file is broken: %v", err)
	}
	strict, err := policy.Parse([]byte(`{"RequirePersonalKeys": true}`), "mdm")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	pol = strict
	mu.Unlock()
	waitLog("RequirePersonalKeys")
	short, cancelShort := context.WithTimeout(ctx, 6*time.Second)
	defer cancelShort()
	if err := dialAndEcho(short, t, p.ControlKey, r.URL(), "", "x"); err == nil {
		t.Fatal("still served against the policy")
	}
}

// A damaged host key stops serving only until it is fixed, and a new key
// reaches the running profiles and the links.
func TestSupervisorHostKey(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	dir := t.TempDir()
	p := sharedProfile(t)
	p.Relays = []string{r.URL()}
	if err := Save(ConfigPath(dir), &Config{Profiles: map[string]*Profile{"echo": p}}); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(HostKeyPath(dir), []byte("junk")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	logs := &syncBuf{}
	keys := make(chan string, 8)
	sv := &Supervisor{Dir: dir, Version: "test", Log: log.New(logs, "", 0), every: 200 * time.Millisecond,
		loadPolicy: func() (*policy.Policy, error) { return &policy.Policy{}, nil },
		hostHook: func(c *host.Config) {
			c.ICE = []proto.ICEServer{}
			keys <- c.HostKey.Public()
		}}
	done := make(chan error, 1)
	go func() { done <- sv.Run(ctx) }()
	defer func() { cancel(); <-done }()
	served := func(what string) string {
		t.Helper()
		select {
		case k := <-keys:
			return k
		case <-time.After(20 * time.Second):
			t.Fatalf("not served %s:\n%s", what, logs.String())
			return ""
		}
	}
	for end := time.Now().Add(20 * time.Second); !strings.Contains(logs.String(), "not serving any profile"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("a damaged key was not reported:\n%s", logs.String())
		}
	}
	if k, err := HostPublic(dir); !errors.Is(err, ErrNoHostProof) {
		t.Errorf("a link would name key %q, which the service does not prove (%v)", k, err)
	}
	if err := os.Remove(HostKeyPath(dir)); err != nil {
		t.Fatal(err)
	}
	first := served("after the damaged key was deleted")
	if k, err := HostPublic(dir); err != nil || k != first {
		t.Errorf("links name key %q, the service uses %q (%v)", k, first, err)
	}
	if err := os.Remove(HostKeyPath(dir)); err != nil {
		t.Fatal(err)
	}
	second := served("with a new key")
	if second == first {
		t.Error("the profile restarted with the old key")
	}
	if k, err := HostPublic(dir); err != nil || k != second {
		t.Errorf("links name key %q, the service uses %q (%v)", k, second, err)
	}
}

func TestHostPublicWithoutService(t *testing.T) {
	dir := t.TempDir()
	k, err := HostPublic(dir)
	if err != nil || k == "" {
		t.Fatalf("no key for links while no service runs: %v", err)
	}
	if again, err := HostPublic(dir); err != nil || again != k {
		t.Errorf("a different key the second time (%v)", err)
	}
}
