//go:build !darwin && !linux

package main

import (
	"context"
	"errors"
)

func readSecret(context.Context, string) (string, error) {
	return "", errors.New("a hidden prompt is not supported on this system")
}
