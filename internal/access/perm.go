package access

import "github.com/dmdhrumilmistry/setu/internal/private"

// checkPrivate refuses a rules file that other users can access: anyone who
// could edit it could let themselves in or lock the owner out.
func checkPrivate(path string) error { return private.Check(path) }
