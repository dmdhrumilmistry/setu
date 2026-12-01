package proto_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/dmdhrumilmistry/setu/internal/desktop"
	"github.com/dmdhrumilmistry/setu/internal/proto"
)

// The web client mirrors this package by hand (web/js), and the phone apps
// run the same JavaScript for remote desktops, so these tests hold the two
// to one protocol: every message type, field, channel label and binary
// constant the JavaScript uses must be the Go one.

func readJS(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "web", "js", name))
	if err != nil {
		t.Fatal(err)
	}
	// Windows checkouts may have CRLF line endings.
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// protoConsts returns the string constants of proto.go whose names start
// with prefix, by value.
func protoConsts(t *testing.T, prefix string) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "proto.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, prefix) || i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, _ := strconv.Unquote(lit.Value)
					out[v] = n.Name
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("no %s constants found", prefix)
	}
	return out
}

// controlFields are the JSON names of proto.Control's fields.
func controlFields() map[string]bool {
	out := map[string]bool{}
	typ := reflect.TypeOf(proto.Control{})
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		out[name] = true
	}
	return out
}

func jsConst(t *testing.T, src, name string) string {
	t.Helper()
	m := regexp.MustCompile(`const ` + name + ` = ([^;]+);`).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("const %s not found", name)
	}
	return strings.Trim(strings.TrimSpace(m[1]), `'"`)
}

// sentControls finds the control frames the JavaScript sends: object
// literals that start with a "t" field.
var sentControl = regexp.MustCompile(`\{\s*t:\s*'([a-z-]+)'\s*(?:,([^{}]*))?\}`)

func TestJavaScriptControlMessages(t *testing.T) {
	ctl := protoConsts(t, "Ctl")
	fields := controlFields()
	seen := map[string]bool{}
	for _, file := range []string{"app.mjs", "desktop.mjs", "upload.mjs"} {
		src := readJS(t, file)
		for _, m := range sentControl.FindAllStringSubmatch(src, -1) {
			typ := m[1]
			seen[typ] = true
			if _, ok := ctl[typ]; !ok {
				t.Errorf("%s sends control %q, which internal/proto does not define", file, typ)
			}
			for _, part := range strings.Split(m[2], ",") {
				key, _, _ := strings.Cut(strings.TrimSpace(part), ":")
				key = strings.TrimSpace(key)
				if key == "" || strings.HasPrefix(key, "...") || !regexp.MustCompile(`^[a-z_]+$`).MatchString(key) {
					continue
				}
				if !fields[key] {
					t.Errorf("%s sends %q with field %q, which proto.Control does not have", file, typ, key)
				}
			}
		}
		// What the client handles from the host: the cases of onMessage.
		if file == "app.mjs" {
			start := strings.Index(src, "async function onMessage(")
			end := strings.Index(src[start:], "\n}\n")
			if start < 0 || end < 0 {
				t.Fatal("onMessage not found in app.mjs")
			}
			body := src[start : start+end]
			for _, m := range regexp.MustCompile(`case '([a-z-]+)':`).FindAllStringSubmatch(body, -1) {
				if _, ok := ctl[m[1]]; !ok {
					t.Errorf("%s handles control %q, which internal/proto does not define", file, m[1])
				}
			}
		}
	}
	for _, typ := range []string{proto.CtlAuth, proto.CtlResize, proto.CtlPing, proto.CtlVisibility, proto.CtlPointer, proto.CtlKey, proto.CtlAck} {
		if !seen[typ] {
			t.Errorf("the web client never sends %q: is the pattern in this test out of date?", typ)
		}
	}
}

func TestJavaScriptConstants(t *testing.T) {
	app := readJS(t, "app.mjs")
	if v := jsConst(t, app, "PROTO_VERSION"); v != strconv.Itoa(proto.Version) {
		t.Errorf("web client protocol version %s, Go %d", v, proto.Version)
	}
	if v := jsConst(t, app, "ERR_RESUME"); v != proto.ErrResume {
		t.Errorf("ERR_RESUME %q, proto.ErrResume %q", v, proto.ErrResume)
	}
	for _, label := range []string{proto.DataChannelLabel, proto.ScreenChannelLabel, proto.AudioChannelLabel} {
		if !strings.Contains(app, "'"+label+"'") {
			t.Errorf("the web client does not use channel label %q", label)
		}
	}
	if !strings.Contains(readJS(t, "upload.mjs"), "'"+proto.UploadChannelLabel+"'") {
		t.Errorf("upload.mjs does not use channel label %q", proto.UploadChannelLabel)
	}
	// Signaling message types.
	sig := protoConsts(t, "Sig")
	for _, m := range regexp.MustCompile(`type: '([a-z]+)'`).FindAllStringSubmatch(app, -1) {
		if _, ok := sig[m[1]]; !ok {
			t.Errorf("app.mjs uses signal type %q, which internal/proto does not define", m[1])
		}
	}

	desk := readJS(t, "desktop.mjs")
	for name, want := range map[string]int{"MSG_TILE": desktop.MsgTile, "MSG_FRAME_END": desktop.MsgFrameEnd, "ENC_PNG": desktop.EncPNG} {
		if v := jsConst(t, desk, name); v != strconv.Itoa(want) {
			t.Errorf("desktop.mjs %s = %s, internal/desktop %d", name, v, want)
		}
	}
	if v := jsConst(t, readJS(t, "audio.mjs"), "MSG_AUDIO"); v != strconv.Itoa(desktop.MsgAudio) {
		t.Errorf("audio.mjs MSG_AUDIO = %s, internal/desktop %d", v, desktop.MsgAudio)
	}
}

// The phone apps draw desktops with these same files: the Android build
// copies them from web/js, and the iOS build bundles them, so they must
// exist and be listed where the apps pick them up.
func TestAppsShareTheDesktopViewer(t *testing.T) {
	shared := []string{"desktop.mjs", "keymap.mjs", "audio.mjs", "upload.mjs"}
	for _, f := range shared {
		if _, err := os.Stat(filepath.Join("..", "..", "web", "js", f)); err != nil {
			t.Error(err)
		}
	}
	// The apps' desktop page carries the web client's markup: every element
	// the viewer looks up must be on it.
	page, err := os.ReadFile(filepath.Join("..", "..", "mobile", "desktop", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`\$\('([a-z-]+)'\)`).FindAllStringSubmatch(readJS(t, "desktop.mjs"), -1) {
		if !strings.Contains(string(page), `id="`+m[1]+`"`) {
			t.Errorf("mobile/desktop/index.html has no element %q, which desktop.mjs uses", m[1])
		}
	}
	for _, p := range []string{"android/app/build.gradle.kts", "ios/project.yml"} {
		b, err := os.ReadFile(filepath.Join("..", "..", p))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range shared {
			if !strings.Contains(string(b), f) && !strings.Contains(string(b), "web/js") {
				t.Errorf("%s does not take %s from web/js", p, f)
			}
		}
	}
}
