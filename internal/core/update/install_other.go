//go:build !linux

package update

import (
	"context"
	"errors"
	"io"
)

var errPlatform = errors.New("in-app installation is only available on Linux")

func currentExecutable() (installTarget, error) {
	return installTarget{}, errPlatform
}

func replaceExecutable(context.Context, installTarget, io.Reader, string) error {
	return errPlatform
}
