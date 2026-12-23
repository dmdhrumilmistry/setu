package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/dmdhrumilmistry/setu/internal/private"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// RegistryKey is where Group Policy, Intune (ADMX ingestion) and other MDMs
// put the policy. HKLM\SOFTWARE\Policies is writable only by administrators.
const RegistryKey = `SOFTWARE\Policies\setu`

func filePaths() []string {
	// Asked from Windows, not from the ProgramData variable, which the user
	// could point elsewhere to make the policy disappear.
	pd, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil || pd == "" {
		pd = `C:\ProgramData`
	}
	return []string{filepath.Join(pd, "setu", "policy.json")}
}

// loadNative reads HKLM\SOFTWARE\Policies\setu. Scalars are values of that
// key (REG_DWORD for booleans and numbers, REG_SZ for text and durations).
// Lists are REG_MULTI_SZ values or a subkey whose values are the items
// (what ADMX <list> elements write); maps are a subkey of name = value.
func loadNative() (*Policy, error) {
	return loadKey(registry.LOCAL_MACHINE, RegistryKey, `HKLM\`+RegistryKey)
}

// loadKey reads a policy from root\path; src names it in messages.
func loadKey(root registry.Key, path, src string) (*Policy, error) {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE|registry.ENUMERATE_SUB_KEYS)
	if errors.Is(err, registry.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("managed policy %s: %w", src, err)
	}
	defer k.Close()

	raw := map[string]any{}
	t := reflect.TypeOf(Policy{})
	known := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		known[strings.ToLower(name)] = true
		v, ok, err := readField(k, name, f.Type)
		if err != nil {
			return nil, fmt.Errorf("managed policy %s\\%s: %w", src, name, err)
		}
		if ok {
			raw[name] = v
		}
	}
	// Unknown values or subkeys are errors, as in the JSON form.
	names, _ := k.ReadValueNames(0)
	subs, _ := k.ReadSubKeyNames(0)
	for _, n := range append(names, subs...) {
		if n != "" && !isGPMarker(n) && !known[strings.ToLower(n)] {
			return nil, fmt.Errorf("managed policy %s: unknown setting %q", src, n)
		}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	return Parse(b, src)
}

func readField(k registry.Key, name string, t reflect.Type) (any, bool, error) {
	switch t.Kind() {
	case reflect.Slice:
		vals, _, err := k.GetStringsValue(name)
		if err == nil {
			return vals, true, nil
		}
		if !errors.Is(err, registry.ErrNotExist) {
			// Ignoring it would drop a restriction the administrator set.
			return nil, false, fmt.Errorf("want a REG_MULTI_SZ value or a subkey: %w", err)
		}
		sub, err := registry.OpenKey(k, name, registry.QUERY_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		defer sub.Close()
		m, err := readStringValues(sub)
		if err != nil {
			return nil, false, err
		}
		keys := make([]string, 0, len(m))
		for n := range m {
			keys = append(keys, n)
		}
		sortItemNames(keys) // ADMX lists are written as "1", "2", ... "10"
		var out []string
		for _, n := range keys {
			out = append(out, m[n])
		}
		return out, true, nil
	case reflect.Map:
		if _, _, err := k.GetValue(name, nil); !errors.Is(err, registry.ErrNotExist) {
			return nil, false, errors.New("want a subkey of name = value, not a value")
		}
		sub, err := registry.OpenKey(k, name, registry.QUERY_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		defer sub.Close()
		m, err := readStringValues(sub)
		return m, err == nil, err
	}
	_, typ, err := k.GetValue(name, nil)
	if errors.Is(err, registry.ErrNotExist) {
		if sub, err := registry.OpenKey(k, name, registry.QUERY_VALUE); err == nil {
			sub.Close()
			return nil, false, errors.New("want a value, not a subkey")
		}
		return nil, false, nil // not set
	}
	if err != nil {
		return nil, false, err
	}
	switch typ {
	case registry.DWORD, registry.QWORD:
		n, _, err := k.GetIntegerValue(name)
		if err != nil {
			return nil, false, err
		}
		if t.Kind() == reflect.Bool {
			return n != 0, true, nil
		}
		return n, true, nil
	case registry.SZ, registry.EXPAND_SZ:
		s, _, err := k.GetStringValue(name)
		if err != nil {
			return nil, false, err
		}
		if t.Kind() == reflect.Bool {
			switch strings.ToLower(s) {
			case "1", "true":
				return true, true, nil
			case "0", "false":
				return false, true, nil
			}
			return nil, false, fmt.Errorf("%q is not a yes or no (use 1 or 0)", s)
		}
		return s, true, nil
	}
	return nil, false, fmt.Errorf("unsupported registry type %d", typ)
}

func readStringValues(k registry.Key) (map[string]string, error) {
	names, err := k.ReadValueNames(0)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, n := range names {
		if isGPMarker(n) {
			continue
		}
		s, _, err := k.GetStringValue(n)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		m[n] = s
	}
	return m, nil
}

// checkAdminOwned refuses a policy file that is not owned by an
// administrator account, or that others can write or replace: a user must
// not be able to plant or edit the policy.
func checkAdminOwned(path string) error {
	if err := checkOwner(path); err != nil {
		return err
	}
	if err := checkOnlyAdminsGrant(path, private.Write); err != nil {
		return err
	}
	// Whoever owns the directory can change its access list at any time.
	dir := filepath.Dir(path)
	if err := checkOwner(dir); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	return checkOnlyAdminsGrant(dir, private.Replace)
}

func checkOwner(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if !private.IsAdmin(owner) {
		return fmt.Errorf("owned by %s, not Administrators or SYSTEM", private.Name(owner))
	}
	return nil
}

// checkOnlyAdminsGrant refuses a path whose access control list gives anyone
// but administrators one of the rights in mask.
func checkOnlyAdminsGrant(path string, mask windows.ACCESS_MASK) error {
	sids, err := private.Grants(path, mask)
	if err != nil {
		return err
	}
	if len(sids) > 0 {
		return fmt.Errorf("%s can be changed by %s, not only by administrators", path, private.Name(sids[0]))
	}
	return nil
}

// isGPMarker reports Group Policy bookkeeping values ("**del.Name",
// "**delvals.", "**DeleteValues", ...), which are not settings.
func isGPMarker(name string) bool { return strings.HasPrefix(name, "**") }

// sortItemNames orders list item names numerically when they are numbers
// (so "10" follows "9"), and by name otherwise.
func sortItemNames(names []string) {
	sort.Slice(names, func(i, j int) bool {
		a, aerr := strconv.Atoi(names[i])
		b, berr := strconv.Atoi(names[j])
		if aerr == nil && berr == nil {
			return a < b
		}
		return names[i] < names[j]
	})
}
