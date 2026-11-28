//go:build !darwin

package macos

import (
	"context"
	"errors"
	"time"
)

const Supported = false

var ErrCancelled = errors.New("cancelled")

var errUnsupported = errors.New("only available on macOS")

func Login(context.Context, time.Duration) (string, error) {
	return "", errors.New("Safari sign-in is only available on macOS; use `psnap login --npsso <token>`")
}

func Notify(string, string) {}

func ChooseFolder(context.Context, string, string) (string, error) { return "", errUnsupported }

func ICloudDrive() string { return "" }
