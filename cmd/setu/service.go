package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/audit"
	"github.com/dmdhrumilmistry/setu/internal/claudeapp"
	"github.com/dmdhrumilmistry/setu/internal/link"
	"github.com/dmdhrumilmistry/setu/internal/policy"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/secure"
	"github.com/dmdhrumilmistry/setu/internal/service"
	"github.com/dmdhrumilmistry/setu/internal/tty"
	"github.com/dmdhrumilmistry/setu/internal/update"
)

const serviceUsage = `setu service - always-on shares with persistent links, started at login.

Usage:
  setu service add [flags] <name> [--] command [args...]   create a profile, print its link and a pairing code, start the service
  setu service add --desktop [flags] <name>               an always-on remote desktop profile
  setu service list                                       list profiles
  setu service link <name> [person]                       show a profile's links (+ QR)
  setu service pair [--for 15m] <name> [person]           a one-time code that lets one more device join
  setu service device list <name>                         the devices a profile admits
  setu service device add [--name N] [--person P|--view] <name> <fingerprint>   admit a device without a code
  setu service device remove <name> <fingerprint>|--all   stop admitting a device (it is disconnected at once)
  setu service access list [name|all]                     the block and allow lists
  setu service access block|allow [--for D] [--note T] <name|all> device|person|network <value>
                                                          keep a device, person or network out, or let only them in
  setu service access remove <name|all> <rule-id>         delete a rule
  setu service auth <name> device|password|none           change how new devices get in
  setu service set [flags] <name>                         change a setting (--idle-timeout, --device-idle, --notify, ...)
  setu service key add [--view] <name> <person>           give one person their own link (audited by name)
  setu service key list <name>                            list the people holding personal keys
  setu service key remove <name> <person>                 revoke one person's link
  setu service rotate [--password] <name>                 new keys: every old link stops working
  setu service enable|disable <name>                      serve / stop serving a profile
  setu service remove <name>                              delete a profile and its keys
  setu service audit [flags] | --off                      send an audit log to an OpenTelemetry collector
  setu service install [--no-start]                       start the service at login (systemd / launchd / Task Scheduler)
  setu service uninstall                                  remove the autostart entry and stop the service
  setu service status                                     autostart, supervisor and profile state
  setu service run [--dir D] [--log-file F]               run the supervisor in the foreground

The running service picks up changes within a few seconds; no restart needed.
Because their links stay valid, profiles admit only paired devices by default:
each device enters a one-time pairing code once and is then recognised by its
device key, which never leaves it. --auth password uses a password instead,
asked once per device.
`

const servicePasswordMin = 12

func runService(args []string) (int, error) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, serviceUsage)
		return 2, nil
	}
	rest := args[1:]
	switch args[0] {
	case "add", "create":
		return serviceAdd(rest)
	case "list", "ls":
		return serviceList()
	case "link", "links":
		return serviceLink(rest)
	case "key", "keys":
		return serviceKey(rest)
	case "pair":
		return servicePair(rest)
	case "device", "devices":
		return serviceDevice(rest)
	case "access", "block", "allow":
		if args[0] != "access" {
			rest = args // `setu service block ...` is short for `access block ...`
		}
		return serviceAccess(rest)
	case "auth":
		return serviceAuth(rest)
	case "set":
		return serviceSet(rest)
	case "rotate":
		return serviceRotate(rest)
	case "enable", "disable":
		return serviceEnable(rest, args[0] == "enable")
	case "remove", "rm", "delete":
		return serviceRemove(rest)
	case "audit":
		return serviceAudit(rest)
	case "install":
		return serviceInstall(rest)
	case "uninstall":
		return 0, service.Uninstall()
	case "status":
		return serviceStatus()
	case "run":
		return serviceRun(rest)
	case "help", "-h", "--help":
		fmt.Print(serviceUsage)
		return 0, nil
	}
	return 2, fmt.Errorf("unknown service command %q\n\n%s", args[0], serviceUsage)
}

// serviceState loads the configuration for a read-modify-write.
type serviceState struct {
	dir, path string
	cfg       *service.Config
	pol       *policy.Policy
	// starting: the caller starts the service right after saving, so
	// save does not tell the user to.
	starting bool
}

func loadService() (*serviceState, error) {
	dir, err := service.Dir()
	if err != nil {
		return nil, err
	}
	path := service.ConfigPath(dir)
	cfg, err := service.Load(path)
	if err != nil {
		return nil, err
	}
	pol, err := policy.Load()
	if err != nil {
		return nil, err
	}
	return &serviceState{dir: dir, path: path, cfg: cfg, pol: pol}, nil
}

// save writes the configuration. The named profiles (the ones this command
// changed) must comply with the managed policy if they are enabled; the
// service enforces the same check before serving anything.
func (s *serviceState) save(changed ...string) error {
	for _, name := range changed {
		if p := s.cfg.Profiles[name]; p != nil && p.Enabled {
			if err := p.CheckPolicy(s.pol, time.Now()); err != nil {
				return fmt.Errorf("profile %s: %w", name, err)
			}
		}
	}
	if err := service.Save(s.path, s.cfg); err != nil {
		return err
	}
	if _, ok := service.RunningPID(service.LockPath(s.dir)); ok {
		fmt.Fprintln(os.Stderr, "\nSaved. The running service applies this within a few seconds.")
	} else if !s.starting {
		fmt.Fprintln(os.Stderr, "\nSaved. The service is not running: start it with `setu service install` (or `setu service run`).")
	}
	return nil
}

// promptNewPassword asks for a new password twice on the terminal.
func promptNewPassword(what string, minLen int) (string, error) {
	if !tty.IsTerminal(os.Stdin) {
		return "", errors.New("a password is needed: run in a terminal, or set SETU_PASSWORD")
	}
	for {
		fmt.Fprintf(os.Stderr, "Choose a %s password: ", what)
		a, err := tty.ReadPassword(os.Stdin)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		fmt.Fprint(os.Stderr, "Repeat password: ")
		b, err := tty.ReadPassword(os.Stdin)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		if a != b {
			fmt.Fprintln(os.Stderr, "passwords do not match")
			continue
		}
		if len(a) < minLen {
			fmt.Fprintf(os.Stderr, "use at least %d characters\n", minLen)
			continue
		}
		return a, nil
	}
}

// profilePassword gets a password for a service profile from SETU_PASSWORD,
// one line of stdin, or a prompt, and returns only its verifier.
func profilePassword(fromStdin bool, minLen int) (*secure.PasswordVerifier, error) {
	pw := os.Getenv("SETU_PASSWORD")
	os.Unsetenv("SETU_PASSWORD")
	if fromStdin {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return nil, errors.New("--password-stdin: no password on stdin")
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	if pw == "" {
		var err error
		if pw, err = promptNewPassword("profile", minLen); err != nil {
			return nil, err
		}
	}
	if len(pw) < minLen {
		return nil, fmt.Errorf("profile passwords need at least %d characters (their links do not expire quickly)", minLen)
	}
	return secure.NewPasswordVerifier(pw)
}

func serviceAdd(args []string) (int, error) {
	fs := flag.NewFlagSet("service add", flag.ExitOnError)
	var relays, stun listFlag
	viewLink := fs.Bool("view-link", false, "also create a shared read-only link")
	var people listFlag
	fs.Var(&people, "person", "give this person their own control link, so the audit log names them (repeatable / comma separated)")
	noShared := fs.Bool("no-shared-key", false, "no shared control link: only people added with --person (or 'setu service key add') can type")
	maxClients := fs.Int("max-clients", 1, "maximum concurrent clients")
	validFor := fs.Duration("valid-for", 90*24*time.Hour, "keys stop working after this long; 'setu service rotate' renews them (0 = never)")
	dir := fs.String("dir", "", "working directory for the command (default: the service's, usually your home)")
	auth := fs.String("auth", "", "how new devices get in: device (each device pairs once with a one-time code; the default), password (asked once per device) or none (the link alone)")
	noPassword := fs.Bool("no-password", false, "same as --auth none: the link alone grants access (not recommended for an always-on share)")
	passwordStdin := fs.Bool("password-stdin", false, "--auth password, reading the password from the first line of stdin")
	passwordEveryJoin := fs.Bool("password-every-join", false, "with --auth password: ask for it on every join, not once per device")
	pairFor := fs.Duration("pair-for", defaultPairFor, "with --auth device: how long the first pairing code works")
	noInstall := fs.Bool("no-install", false, "do not start the service, or register it to start at login")
	noNotify := fs.Bool("no-notify", false, "no desktop notification on this computer when someone connects")
	deviceIdle := fs.Duration("device-idle", defaultDeviceIdle, "forget a device that has not joined for this long, so a lost or retired one loses access (0 = never)")
	fs.Var(&relays, "relay", "nostr relay URL(s) (default: built-in public relays)")
	fs.Var(&stun, "stun", "STUN server URL(s) (default Google STUN)")
	turn := fs.String("turn", "", "TURN server URL for strict NATs (credential from SETU_TURN_PASSWORD)")
	turnUser := fs.String("turn-user", "", "TURN username")
	webURL := fs.String("web-url", link.DefaultWebURL, "base URL of the web client")
	recordDir := fs.String("record-dir", "", "record each session's terminal output to a new file in this folder (asciicast v2)")
	idleTimeout := fs.Duration("idle-timeout", 0, "disconnect control clients after this long without input (e.g. 15m); 0 = never")
	noUpload := fs.Bool("no-upload", false, "do not accept file uploads from clients (they go to ~/Downloads/setu otherwise)")
	desktopMode := fs.Bool("desktop", false, "share this computer's desktop (screen, mouse, keyboard, clipboard) instead of a command")
	display := fs.Int("display", -1, "with --desktop: display to share, by number (0 = first); -1 = the primary display")
	fps := fs.Int("fps", 0, "with --desktop: maximum frames per second (1-60; 0 = default)")
	audio := fs.Bool("audio", false, "with --desktop: also share this computer's sound with clients that turn it on")
	claudeApp := fs.Bool("claude-app", false, "when the command is Claude Code: also show the session in the Claude app and at claude.ai/code (Claude Code's Remote Control, through Anthropic)")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "Usage: setu service add [flags] <name> [--] command [args...]\n       setu service add --desktop [flags] <name>\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	rest := fs.Args()
	if len(rest) > 1 && rest[1] == "--" {
		rest = append(rest[:1], rest[2:]...)
	}
	if (*desktopMode && len(rest) != 1) || (!*desktopMode && len(rest) < 2) {
		fs.Usage()
		return 2, nil
	}
	name, command := rest[0], rest[1:]
	if *desktopMode && (*dir != "" || *fps < 0 || *fps > 60 || *display < -1) {
		return 2, errors.New("--desktop takes no --dir, --fps must be 1-60 and --display -1 or a display number")
	}
	if *audio && !*desktopMode {
		return 2, errors.New("--audio is for --desktop profiles")
	}
	if *claudeApp {
		if *desktopMode {
			return 2, errors.New("--claude-app is for profiles that run Claude Code, not --desktop")
		}
		var err error
		if command, err = claudeapp.Enable(command, name); err != nil {
			return 2, err
		}
	}
	if err := service.ValidName(name); err != nil {
		return 1, err
	}
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	if _, exists := st.cfg.Profiles[name]; exists {
		return 1, fmt.Errorf("profile %q already exists (use `setu service rotate` or `setu service remove`)", name)
	}
	if err := st.pol.CheckService(); err != nil {
		return 1, err
	}
	if *desktopMode {
		if err := st.pol.CheckDesktop(false); err != nil {
			return 1, err
		}
		if err := checkAudio(st.pol, *audio); err != nil {
			return 1, err
		}
	}
	// Under a managed policy, unset options default to what it allows.
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if st.pol.RequirePersonalKeys {
		if len(people) == 0 {
			return 1, &policy.Violation{Key: "RequirePersonalKeys", Msg: "name the people who may connect with --person"}
		}
		*noShared = true
	}
	if max := st.pol.MaxKeyValidity.D(); max > 0 && !set["valid-for"] {
		*validFor = min(*validFor, max)
	}
	if *idleTimeout, err = st.pol.IdleTimeout(*idleTimeout, set["idle-timeout"]); err != nil {
		return 1, err
	}
	if *maxClients, err = st.pol.Clients(*maxClients, set["max-clients"]); err != nil {
		return 1, err
	}
	mode, err := authMode(*auth, *noPassword, *passwordStdin || *passwordEveryJoin, st.pol)
	if err != nil {
		return 2, err
	}
	if *passwordEveryJoin && mode != service.AuthPassword {
		return 2, errors.New("--password-every-join needs --auth password")
	}
	if err := checkPairFor(*pairFor); err != nil {
		return 2, err
	}
	if mode == service.AuthDevices {
		if !set["pair-for"] && st.pol.MaxPairingTime > 0 {
			*pairFor = min(*pairFor, st.pol.MaxPairingTime.D())
		}
		if err := st.pol.CheckPairing(*pairFor); err != nil {
			return 1, err
		}
	}
	// Resolve the command now: the service's PATH may differ, and a fixed
	// path cannot be hijacked by a directory added to PATH later.
	if !*desktopMode {
		exe, err := exec.LookPath(command[0])
		if err != nil {
			return 1, err
		}
		if command[0], err = filepath.Abs(exe); err != nil {
			return 1, err
		}
	}
	if *dir != "" {
		if *dir, err = filepath.Abs(*dir); err != nil {
			return 1, err
		}
	}
	if *recordDir != "" {
		if *recordDir, err = filepath.Abs(*recordDir); err != nil {
			return 1, err
		}
	}

	now := time.Now()
	p := &service.Profile{
		Command:      command,
		Dir:          *dir,
		Enabled:      true,
		MaxClients:   *maxClients,
		ValidFor:     service.Duration(*validFor),
		Relays:       relays,
		STUN:         stun,
		TURN:         *turn,
		TURNUser:     *turnUser,
		TURNPassword: os.Getenv("SETU_TURN_PASSWORD"),
		WebURL:       *webURL,
		NoUpload:     *noUpload,
		IdleTimeout:  service.Duration(*idleTimeout),
		RecordDir:    *recordDir,
		DeviceIdle:   service.Duration(*deviceIdle),
		NoNotify:     *noNotify,
		Created:      now.UTC(),
	}
	if *desktopMode {
		p.Command = nil
		p.Desktop = &service.DesktopProfile{FPS: *fps, Display: *display, Audio: *audio}
		if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
			// The service starts without the graphical session's environment.
			p.Desktop.X11Display, p.Desktop.XAuthority = os.Getenv("DISPLAY"), os.Getenv("XAUTHORITY")
			if os.Getenv("XDG_SESSION_TYPE") == "wayland" {
				return 1, errors.New("--desktop: Wayland sessions are not supported yet; log in with an X11 session (for example \"Ubuntu on Xorg\") and add the profile from there")
			}
			if p.Desktop.X11Display == "" {
				return 1, errors.New("--desktop: DISPLAY is not set; run this in a terminal inside your graphical (X11) session, so the service knows which display to share")
			}
		}
	}
	switch mode {
	case service.AuthDevices:
		p.RequireDevice = true
	case service.AuthPassword:
		if p.Password, err = profilePassword(*passwordStdin, st.pol.MinPassword(servicePasswordMin)); err != nil {
			return 1, err
		}
		p.PasswordEveryJoin = *passwordEveryJoin
	}
	if *noShared && len(people) == 0 {
		return 1, errors.New("--no-shared-key needs at least one --person")
	}
	if err := p.NewKeys(!*noShared, *viewLink, now); err != nil {
		return 1, err
	}
	for _, person := range people {
		if err := p.AddPersonalKey(person, proto.RoleControl, now); err != nil {
			return 1, err
		}
	}
	if err := p.Validate(); err != nil {
		return 1, err
	}
	// A profile of the same name may have been removed by hand: its
	// devices must not carry over.
	if err := service.UpdateDevices(st.dir, func(ds *service.DeviceState) error {
		delete(ds.Profiles, name)
		return nil
	}); err != nil {
		return 1, err
	}
	st.cfg.Profiles[name] = p
	st.starting = !*noInstall
	if err := st.save(name); err != nil {
		return 1, err
	}
	host := hostPublic(st.dir)
	printProfile(name, host, p, "")
	if p.RequireDevice {
		code, exp, err := newPairing(st.dir, name, *pairFor)
		if err != nil {
			return 1, err
		}
		printPairing(name, host, code, exp, p, "")
	}
	if *desktopMode {
		printDesktopServiceNotes()
	}
	if *claudeApp {
		printClaudeApp()
	}
	startService(st.dir, *noInstall)
	return 0, nil
}

// defaultDeviceIdle is how long a device may go unused before a profile
// forgets it.
const defaultDeviceIdle = 90 * 24 * time.Hour

// defaultPairFor is how long a pairing code works by default: long enough
// to pick up the other device, short enough not to linger.
const defaultPairFor = service.DefaultPairFor

func checkPairFor(d time.Duration) error {
	if d < time.Minute || d > 24*time.Hour {
		return errors.New("a pairing code must work for between 1m and 24h")
	}
	return nil
}

// authMode resolves --auth (and the older --no-password / password flags)
// to a profile auth mode. Paired devices are the default, unless the
// managed policy requires a password.
func authMode(auth string, noPassword, passwordFlags bool, pol *policy.Policy) (string, error) {
	switch {
	case auth == "" && noPassword:
		auth = service.AuthNone
	case auth == "" && pol != nil && pol.RequireDevicePairing:
		auth = service.AuthDevices
	case auth == "" && (passwordFlags || (pol != nil && pol.RequirePassword)):
		auth = service.AuthPassword
	case auth == "":
		auth = service.AuthDevices
	case noPassword && auth != service.AuthNone:
		return "", fmt.Errorf("--no-password contradicts --auth %s", auth)
	}
	switch auth {
	case service.AuthDevices, service.AuthPassword, service.AuthNone:
		return auth, nil
	}
	return "", fmt.Errorf("--auth %q: want device, password or none", auth)
}

// newPairing replaces the profile's pairing code with a new one.
func newPairing(dir, name string, d time.Duration) (code string, expires time.Time, err error) {
	return service.NewPairing(dir, name, d)
}

// printPairing shows a new pairing code, and a pairing link that carries it
// (person's control link, or the shared one), so a phone pairs with one scan.
func printPairing(name, host, code string, expires time.Time, p *service.Profile, person string) {
	until := expires.Local().Format("15:04")
	key := p.ControlKey
	if k := p.PersonalKeys[person]; k != nil {
		key = k.Key
	} else if key == "" {
		for _, who := range p.People() {
			if k := p.PersonalKeys[who]; k.Role == proto.RoleControl {
				key = k.Key
				break
			}
		}
	}
	if key != "" {
		l := link.Build(p.WebURL, link.Invite{Secret: key, Relays: p.Relays, Pairing: code, Host: host})
		printLink(os.Stderr, "\x1b[1;32mPAIRING link\x1b[0m - scan it on the device you want to use; works once, until "+until+":", l)
	}
	fmt.Fprintf(os.Stderr, "\n\x1b[1mPAIRING CODE  %s\x1b[0m  (one device, until %s)\n", code, until)
	fmt.Fprintf(os.Stderr, "Scan the pairing link, or open the normal link and type this code when it asks. From then on that\n"+
		"device is recognised by its device key and never needs a code again. Pair another device with\n"+
		"`setu service pair %s`; list or remove devices with `setu service device list %s`.\n", name, name)
}

// startService makes sure the supervisor runs, registering it to start at
// login if it does not: a profile does nothing until then.
func startService(dir string, skip bool) {
	if _, ok := service.RunningPID(service.LockPath(dir)); ok {
		return
	}
	if skip {
		return // save already said how to start it
	}
	msg, err := installAutostart(dir, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nCould not start the service: %v\nStart it with `setu service install` (or `setu service run`).\n", err)
		return
	}
	fmt.Fprintf(os.Stderr, "\n%s\nIt starts at login from now on (undo with `setu service uninstall`).\n", msg)
}

// printDesktopServiceNotes says what each system needs before an
// always-on desktop profile works.
// checkAudio refuses sharing sound when the policy forbids it.
func checkAudio(pol *policy.Policy, on bool) error {
	if !on {
		return nil
	}
	return pol.CheckAudio()
}

func printDesktopServiceNotes() {
	exe, _ := os.Executable()
	var note string
	switch runtime.GOOS {
	case "darwin":
		note = "On macOS the service runs setu itself (" + exe + "), not your terminal: when it starts, allow\n" +
			"\"setu\" under System Settings > Privacy & Security > Screen & System Audio Recording and Accessibility.\n" +
			"macOS ties these permissions to this exact binary, so allow them again after updating setu."
	case "windows":
		note = "The service runs in your session after you log in. Windows lets no program see or control the\n" +
			"lock screen or UAC prompts, so a locked session cannot be used remotely: keep it logged in and unlocked."
	default:
		note = "The service shares display " + os.Getenv("DISPLAY") + " (captured now). It needs an X11 session: Wayland is not supported yet,\n" +
			"and the session must be logged in while you connect."
	}
	fmt.Fprintf(os.Stderr, "\nRemote desktop: %s\nStart serving with `setu service install` (or `setu service run`).\n", note)
}

// hostPublic returns the host key's public half for links. Without it the
// links still work, but cannot prove which computer answers, so say so.
func hostPublic(dir string) string {
	k, err := service.HostPublic(dir)
	if err == nil {
		return k
	}
	fmt.Fprintf(os.Stderr, "\nWARNING: %v.\nThe links below work, but do not identify this computer.\n", err)
	if errors.Is(err, service.ErrNoHostProof) {
		fmt.Fprintln(os.Stderr, "After an update the service restarts by itself once nobody has been connected for two minutes;\n"+
			"then print the links again with `setu service link`. If this stays, see `setu service status`.")
	}
	return ""
}

// printProfile prints a profile's links (only person's, if person is set)
// and its security settings.
func printProfile(name, host string, p *service.Profile, person string) {
	fmt.Fprintf(os.Stderr, "\nProfile %s: %s\n", name, p.Label())
	for _, l := range p.Links(host) {
		if person != "" && l.Person != person {
			continue
		}
		var title string
		switch {
		case l.Person != "" && l.Role == proto.RoleControl:
			title = fmt.Sprintf("\x1b[1;31mCONTROL link for %s\x1b[0m - give it only to %s; their commands are logged under that name:", l.Person, l.Person)
		case l.Person != "":
			title = fmt.Sprintf("\x1b[1;33mVIEW-ONLY link for %s\x1b[0m - can watch, cannot type:", l.Person)
		case l.Role == proto.RoleControl:
			title = "\x1b[1;31mSHARED CONTROL link\x1b[0m - anyone holding it can type; the audit log cannot tell holders apart:"
		default:
			title = "\x1b[1;33mSHARED VIEW-ONLY link\x1b[0m - can watch, cannot type:"
		}
		printLink(os.Stderr, title, l.URL)
	}
	var notes []string
	switch {
	case p.RequireDevice:
		notes = append(notes, "paired devices only (`setu service pair "+name+"` lets one more in)")
	case p.Password != nil && p.PasswordEveryJoin:
		notes = append(notes, "password required on every join")
	case p.Password != nil:
		notes = append(notes, "password required once per device")
	default:
		notes = append(notes, "\x1b[1;31mno password: the link alone grants a shell\x1b[0m")
	}
	if !p.ExpiresAt.IsZero() {
		notes = append(notes, "keys expire "+p.ExpiresAt.Local().Format("2006-01-02 15:04"))
	}
	notes = append(notes, fmt.Sprintf("max %d client(s)", p.MaxClients))
	fmt.Fprintf(os.Stderr, "\nSecurity: %s. Compare the verification code shown on both sides.\n", strings.Join(notes, ", "))
}

func oneName(args []string, cmd string) (string, error) {
	if len(args) != 1 {
		return "", fmt.Errorf("usage: setu service %s <name>", cmd)
	}
	return args[0], nil
}

func serviceList() (int, error) {
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	if len(st.cfg.Profiles) == 0 {
		fmt.Println("no service profiles (create one with `setu service add <name> -- <command>`)")
		return 0, nil
	}
	now := time.Now()
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	devices, err := service.LoadDevices(st.dir)
	if err != nil {
		return 1, err
	}
	fmt.Fprintln(w, "NAME\tSTATE\tAUTH\tDEVICES\tCLIENTS\tEXPIRES\tCOMMAND")
	for _, name := range st.cfg.Names() {
		p := st.cfg.Profiles[name]
		state := "enabled"
		switch {
		case !p.Enabled:
			state = "disabled"
		case !p.Active(now):
			state = "expired"
		}
		exp := "never"
		if !p.ExpiresAt.IsZero() {
			exp = p.ExpiresAt.Local().Format("2006-01-02")
		}
		n := 0
		if pd := devices.Profiles[name]; pd != nil {
			n = len(pd.Devices)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\t%s\n", name, state, p.AuthMode(), n, p.MaxClients, exp, p.Label())
	}
	return 0, w.Flush()
}

func serviceLink(args []string) (int, error) {
	if len(args) < 1 || len(args) > 2 {
		return 2, errors.New("usage: setu service link <name> [person]")
	}
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	p, err := st.cfg.Get(args[0])
	if err != nil {
		return 1, err
	}
	person := ""
	if len(args) == 2 {
		person = args[1]
		if _, ok := p.PersonalKeys[person]; !ok {
			return 1, fmt.Errorf("%s has no personal key on %s (see `setu service key list %s`)", person, args[0], args[0])
		}
	}
	host := hostPublic(st.dir)
	printProfile(args[0], host, p, person)
	return 0, nil
}

func serviceKey(args []string) (int, error) {
	usage := errors.New("usage: setu service key add [--view] <name> <person> | key list <name> | key remove <name> <person>")
	if len(args) == 0 {
		return 2, usage
	}
	fs := flag.NewFlagSet("service key "+args[0], flag.ExitOnError)
	view := fs.Bool("view", false, "the person can watch but not type")
	_ = fs.Parse(args[1:])
	rest := fs.Args()
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	switch args[0] {
	case "add":
		if len(rest) != 2 {
			return 2, usage
		}
		p, err := st.cfg.Get(rest[0])
		if err != nil {
			return 1, err
		}
		role := proto.RoleControl
		if *view {
			role = proto.RoleView
		}
		if err := p.AddPersonalKey(rest[1], role, time.Now()); err != nil {
			return 1, err
		}
		if err := p.Validate(); err != nil {
			return 1, err
		}
		if err := st.save(rest[0]); err != nil {
			return 1, err
		}
		host := hostPublic(st.dir)
		printProfile(rest[0], host, p, rest[1])
		return 0, nil
	case "remove", "rm", "revoke":
		if len(rest) != 2 {
			return 2, usage
		}
		p, err := st.cfg.Get(rest[0])
		if err != nil {
			return 1, err
		}
		if _, ok := p.PersonalKeys[rest[1]]; !ok {
			return 1, fmt.Errorf("%s has no personal key on %s", rest[1], rest[0])
		}
		delete(p.PersonalKeys, rest[1])
		if err := p.Validate(); err != nil {
			return 1, fmt.Errorf("cannot remove the last key: %w (remove the profile instead)", err)
		}
		if err := st.save(); err != nil {
			return 1, err
		}
		n := 0
		if err := service.UpdateDevices(st.dir, func(ds *service.DeviceState) error {
			n = ds.Profile(rest[0]).Forget(rest[1], "")
			return nil
		}); err != nil {
			return 1, err
		}
		fmt.Fprintf(os.Stderr, "revoked %s's link to %s (and %d device(s) paired through it)\n", rest[1], rest[0], n)
		return 0, nil
	case "list", "ls":
		if len(rest) != 1 {
			return 2, usage
		}
		p, err := st.cfg.Get(rest[0])
		if err != nil {
			return 1, err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "PERSON\tROLE\tCREATED")
		if p.ControlKey != "" {
			fmt.Fprintln(w, "(shared link)\tcontrol\t-")
		}
		if p.ViewKey != "" {
			fmt.Fprintln(w, "(shared link)\tview\t-")
		}
		for _, person := range p.People() {
			k := p.PersonalKeys[person]
			fmt.Fprintf(w, "%s\t%s\t%s\n", person, k.Role, k.Created.Local().Format("2006-01-02"))
		}
		return 0, w.Flush()
	}
	return 2, usage
}

func serviceRotate(args []string) (int, error) {
	fs := flag.NewFlagSet("service rotate", flag.ExitOnError)
	newPassword := fs.Bool("password", false, "also set a new password")
	passwordStdin := fs.Bool("password-stdin", false, "read the new password from the first line of stdin")
	_ = fs.Parse(args)
	name, err := oneName(fs.Args(), "rotate")
	if err != nil {
		return 2, err
	}
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	p, err := st.cfg.Get(name)
	if err != nil {
		return 1, err
	}
	if *newPassword || *passwordStdin {
		if p.RequireDevice {
			return 1, fmt.Errorf("%s admits paired devices and has no password (see `setu service auth`)", name)
		}
		if p.Password, err = profilePassword(*passwordStdin, st.pol.MinPassword(servicePasswordMin)); err != nil {
			return 1, err
		}
	}
	now := time.Now()
	if err := p.Rotate(now); err != nil {
		return 1, err
	}
	p.Rotated = now.UTC()
	if err := st.save(name); err != nil {
		return 1, err
	}
	if *newPassword || *passwordStdin {
		// Devices that proved the old password must prove the new one. Only
		// now: until the profile was saved, the host could remember more.
		if err := forgetDevices(st.dir, name, service.HowPassword); err != nil {
			return 1, err
		}
	}
	fmt.Fprintln(os.Stderr, "New keys created for everyone; the old links no longer work.")
	host := hostPublic(st.dir)
	printProfile(name, host, p, "")
	return 0, nil
}

func serviceEnable(args []string, enable bool) (int, error) {
	cmd := "disable"
	if enable {
		cmd = "enable"
	}
	name, err := oneName(args, cmd)
	if err != nil {
		return 2, err
	}
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	p, err := st.cfg.Get(name)
	if err != nil {
		return 1, err
	}
	p.Enabled = enable
	if enable && !p.Active(time.Now()) {
		return 1, fmt.Errorf("profile %q has expired keys: run `setu service rotate %s`", name, name)
	}
	if err := st.save(name); err != nil {
		return 1, err
	}
	return 0, nil
}

func serviceRemove(args []string) (int, error) {
	name, err := oneName(args, "remove")
	if err != nil {
		return 2, err
	}
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	if _, err := st.cfg.Get(name); err != nil {
		return 1, err
	}
	delete(st.cfg.Profiles, name)
	if err := st.save(); err != nil {
		return 1, err
	}
	if err := service.UpdateDevices(st.dir, func(ds *service.DeviceState) error {
		delete(ds.Profiles, name)
		return nil
	}); err != nil {
		return 1, err
	}
	fmt.Fprintf(os.Stderr, "removed %s; its links no longer work\n", name)
	return 0, nil
}

func serviceAudit(args []string) (int, error) {
	fs := flag.NewFlagSet("service audit", flag.ExitOnError)
	opts := addAuditFlags(fs, "", true)
	off := fs.Bool("off", false, "stop auditing")
	headersStdin := fs.Bool("headers-stdin", false, "read collector headers (Name=value,...) from stdin instead of OTEL_EXPORTER_OTLP_HEADERS")
	noVerify := fs.Bool("no-verify", false, "save without sending a test record to the collector")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "Usage: setu service audit [flags] | --off\n\nCredentials come from OTEL_EXPORTER_OTLP_HEADERS or --headers-stdin and are stored in the\nservice config (owner-only file), never on the command line.\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	if *off {
		st.cfg.Audit = audit.Config{}
		fmt.Fprintln(os.Stderr, "auditing disabled")
		return 0, st.save()
	}
	if fs.NFlag() == 0 && st.cfg.Audit.Enabled() {
		a := st.cfg.Audit
		fmt.Printf("endpoint: %s\ninput: %s\nrequired: %v\nheaders: %d set\n", a.Endpoint, orDefault(a.Input, audit.InputLines), a.Required, len(a.Headers))
		return 0, nil
	}
	c, err := opts.config()
	if err != nil {
		return 1, err
	}
	if *headersStdin {
		h, err := readHeadersStdin()
		if err != nil {
			return 1, err
		}
		c.Headers = h
	}
	if !*noVerify {
		probe := c
		probe.Required = true
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		l, err := audit.New(ctx, probe, audit.Options{Version: versionString()})
		cancel()
		if err != nil {
			return 1, fmt.Errorf("%w\n(fix the collector settings, or save anyway with --no-verify)", err)
		}
		_ = l.Shutdown(context.Background())
		fmt.Fprintf(os.Stderr, "collector %s accepted a test record\n", collectorHost(c.Endpoint))
	}
	st.cfg.Audit = c
	return 0, st.save()
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func serviceInstall(args []string) (int, error) {
	fs := flag.NewFlagSet("service install", flag.ExitOnError)
	noStart := fs.Bool("no-start", false, "register autostart without starting the service now")
	_ = fs.Parse(args)
	pol, err := policy.Load()
	if err != nil {
		return 1, err
	}
	if err := pol.CheckService(); err != nil {
		return 1, err
	}
	dir, err := service.Dir()
	if err != nil {
		return 1, err
	}
	msg, err := installAutostart(dir, !*noStart)
	if err != nil {
		return 1, err
	}
	fmt.Println(msg)
	if cfg, err := service.Load(service.ConfigPath(dir)); err == nil && len(cfg.Profiles) == 0 {
		fmt.Println("\nNo profiles yet: add one with `setu service add <name> -- <command>`.")
	}
	return 0, nil
}

// installAutostart registers this setu binary to run the service at login,
// and starts it now if start is set.
func installAutostart(dir string, start bool) (string, error) {
	if err := service.EnsureDir(dir); err != nil {
		return "", err
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", err
	}
	if strings.Contains(exe, "go-build") {
		return "", errors.New("this binary is temporary (go run); install from a built setu binary")
	}
	u := service.Unit{Exe: exe, Dir: dir, LogFile: service.LogPath(dir)}
	if runtime.GOOS != "windows" {
		u.Path = os.Getenv("PATH")
	}
	return service.Install(u, start)
}

func serviceStatus() (int, error) {
	st, err := loadService()
	if err != nil {
		return 1, err
	}
	fmt.Println("autostart: ", service.AutostartStatus())
	if pid, ok := service.RunningPID(service.LockPath(st.dir)); ok {
		fmt.Printf("supervisor: running (pid %d)\n", pid)
	} else {
		fmt.Println("supervisor: not running")
	}
	if st.pol.Managed() {
		fmt.Printf("policy:     %s (hash %s; see `setu policy`)\n", st.pol.Source(), st.pol.Hash())
	}
	effective, err := st.pol.AuditConfig(st.cfg.Audit)
	if err != nil {
		effective, _ = st.pol.AuditConfig(audit.Config{})
	}
	switch {
	case st.pol.AuditEndpoint != "":
		fmt.Printf("audit:      %s (required=%v, enforced by policy)\n", collectorHost(effective.Endpoint), effective.Required)
	case effective.Enabled():
		fmt.Printf("audit:      %s (required=%v)\n", collectorHost(effective.Endpoint), effective.Required)
	default:
		fmt.Println("audit:      off")
	}
	fmt.Println("state dir: ", st.dir)
	fmt.Println()
	return serviceList()
}

func serviceRun(args []string) (int, error) {
	fs := flag.NewFlagSet("service run", flag.ExitOnError)
	dir := fs.String("dir", "", "service state directory (default: the per-user one)")
	logFile := fs.String("log-file", "", "append the supervisor log to this file instead of stderr")
	noConsole := fs.Bool("no-console", false, "Windows: release the console window (used by the scheduled task)")
	_ = fs.Parse(args)
	if *dir == "" {
		d, err := service.Dir()
		if err != nil {
			return 1, err
		}
		*dir = d
	}
	if err := service.EnsureDir(*dir); err != nil {
		return 1, err
	}
	out := os.Stderr
	if *logFile != "" {
		f, err := service.OpenLog(*logFile)
		if err != nil {
			return 1, err
		}
		defer f.Close()
		out = f
	}
	if *noConsole {
		service.DetachConsole()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	sv := &service.Supervisor{Dir: *dir, Version: versionString(), Release: version, Log: log.New(out, "", log.LstdFlags)}
	err := sv.Run(ctx)
	if errors.Is(err, service.ErrUpdated) {
		exe, xerr := update.Executable()
		if xerr == nil {
			xerr = reexec(exe, os.Args[1:])
		}
		fmt.Fprintln(out, "setu service: could not restart into the update:", xerr)
		return 1, xerr // the service manager restarts it
	}
	if err != nil {
		fmt.Fprintln(out, "setu service:", err)
		return 1, err
	}
	return 0, nil
}
