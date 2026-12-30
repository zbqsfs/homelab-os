//go:build !linux

package observe

import (
	"context"
	"errors"
	"time"
)

// Configuration validation is portable. Starting the observer requires
// Linux mount, process and resource checks. Never start without them.
func (*Profile) serve(context.Context, string, string, string, time.Duration) error {
	return errors.New("the household observer requires Linux")
}
