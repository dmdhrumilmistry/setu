package private

import (
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Access rights that let someone read or change a file's contents, remove
// it, or give themselves those rights.
const (
	fileReadData    = 0x1
	fileWriteData   = 0x2
	fileAppendData  = 0x4
	fileDeleteChild = 0x40

	Read  windows.ACCESS_MASK = fileReadData | windows.GENERIC_READ | windows.GENERIC_ALL
	Write windows.ACCESS_MASK = fileWriteData | fileAppendData | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.GENERIC_WRITE | windows.GENERIC_ALL
	// Replace is what lets someone swap a file inside a directory. Adding
	// other files to it is not included: the ProgramData folder allows that.
	Replace windows.ACCESS_MASK = fileDeleteChild | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_ALL
)

// conditional ACEs have the layout of ordinary ones up to the SID.
const accessAllowedCallbackACE = 9

// Grants lists the accounts, other than SYSTEM and Administrators, that
// path's access control list gives any of the rights in mask.
func Grants(path string, mask windows.ACCESS_MASK) ([]*windows.SID, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, fmt.Errorf("%s: access control list: %w", path, err)
	}
	if dacl == nil { // no list at all: everyone has full access
		everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
		return []*windows.SID{everyone}, err
	}
	var out []*windows.SID
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return nil, fmt.Errorf("%s: access control list: %w", path, err)
		}
		if t := ace.Header.AceType; t != windows.ACCESS_ALLOWED_ACE_TYPE && t != accessAllowedCallbackACE {
			continue
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Mask&mask == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.IsWellKnown(windows.WinLocalSystemSid) || IsAdmin(sid) {
			continue
		}
		c, err := sid.Copy()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// IsAdmin reports whether sid is an administrators' account: the group,
// SYSTEM or TrustedInstaller.
func IsAdmin(sid *windows.SID) bool {
	return sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.IsWellKnown(windows.WinLocalSystemSid) ||
		sid.String() == "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
}

// Name describes an account for messages.
func Name(sid *windows.SID) string {
	if account, domain, _, err := sid.LookupAccount(""); err == nil {
		if domain == "" {
			return account
		}
		return domain + `\` + account
	}
	return sid.String()
}

func currentUser() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return u.User.Sid.Copy()
}

// Check refuses a file that other users can read or change. Files under
// %LOCALAPPDATA% inherit a suitable list, but the directory can be moved
// (SETU_SERVICE_DIR) to a place that every user of the computer can read.
func Check(path string) error {
	me, err := currentUser()
	if err != nil {
		return err
	}
	sids, err := Grants(path, Read|Write)
	if err != nil {
		return err
	}
	var names, remove []string
	for _, sid := range sids {
		// S-1-3-4 (OWNER RIGHTS) is the owner; S-1-15-* are the user's own
		// sandboxed apps, not other accounts.
		if s := sid.String(); sid.Equals(me) || s == "S-1-3-4" || strings.HasPrefix(s, "S-1-15-") {
			continue
		}
		names = append(names, Name(sid))
		remove = append(remove, `"*`+sid.String()+`"`)
	}
	if len(names) == 0 {
		return nil
	}
	// SIDs only: they need no variable, which cmd and PowerShell write
	// differently, and are the same in every language.
	return fmt.Errorf(`%s is accessible by other users (%s); run: icacls "%s" /inheritance:r /remove:g %s /grant:r "*%s:F" "*S-1-5-18:F" "*S-1-5-32-544:F"`,
		path, strings.Join(names, ", "), path, strings.Join(remove, " "), me)
}

// CheckInfo is Check for a file already open.
func CheckInfo(path string, _ os.FileInfo) error { return Check(path) }

// Restrict gives a file an access control list of its own that admits only
// the current user, SYSTEM and Administrators, whatever its directory grants.
func Restrict(path string) error {
	me, err := currentUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + me.String() + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
