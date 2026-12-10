//go:build !linux

package vfs

import (
	"errors"
	"os"
)

var memfdDisabled bool

func newKernelFile(string) (*os.File, error) { return nil, errors.ErrUnsupported }

func reopen(*os.File, int, string) (*os.File, error) { return nil, errors.ErrUnsupported }

func procPath(*os.File) string { return "" }
