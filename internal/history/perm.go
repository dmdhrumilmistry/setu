package history

import (
	"os"

	"github.com/dmdhrumilmistry/setu/internal/private"
)

// checkPrivate refuses a history file that other users can access: it says
// who connected from where, so it gets the same care as service.log.
func checkPrivate(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	return private.CheckInfo(f.Name(), st)
}
