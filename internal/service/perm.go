package service

import (
	"fmt"

	"github.com/dmdhrumilmistry/setu/internal/private"
)

// checkPrivate refuses a secrets file that other users can access.
func checkPrivate(path string) error {
	if err := private.Check(path); err != nil {
		return fmt.Errorf("it holds secrets: %w", err)
	}
	return nil
}
