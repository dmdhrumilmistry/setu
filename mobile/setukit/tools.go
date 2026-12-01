//go:build tools

package setukit

// gomobile bind needs golang.org/x/mobile/bind in this module; the tag
// keeps it out of every build.
import _ "golang.org/x/mobile/bind"
