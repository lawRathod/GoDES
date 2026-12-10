//go:build !linux

package vfs

import (
	"errors"
	"os"
)

var memfdDisabled bool

func newKernelFile(string) (*os.File, error) { return nil, errors.ErrUnsupported }

func reopen(*os.File, int, string) (*os.File, error) { return nil, errors.ErrUnsupported }

func reopenFD(*os.File, int) (int, error) { return -1, errors.ErrUnsupported }

func openHostDir(string) (int, error) { return -1, errors.ErrUnsupported }

func procPath(*os.File) string { return "" }

func hostMkdir(string) error { return errors.ErrUnsupported }

func hostSymlink(string, string) error { return errors.ErrUnsupported }

func hostRename(string, string) error { return errors.ErrUnsupported }

func hostUnlink(string) error { return errors.ErrUnsupported }

func hostRmdir(string) error { return errors.ErrUnsupported }

func hostRemoveAll(p string) error { return os.RemoveAll(p) }

func hostClearDir(string) error { return errors.ErrUnsupported }
