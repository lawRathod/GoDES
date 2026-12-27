//go:build !linux

package vfs

import (
	"errors"
	"os"
)

var memfdDisabled bool

func newKernelFile(string) (*os.File, error) { return nil, errors.ErrUnsupported }

func newKernelFD(string) (int, string, error) { return -1, "", errors.ErrUnsupported }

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

func fdSize(int) (int64, error) { return 0, errors.ErrUnsupported }

func fdReadAt(int, []byte, int64) error { return errors.ErrUnsupported }

func fdWriteAt(int, []byte, int64) error { return errors.ErrUnsupported }

func fdTruncate(int, int64) error { return errors.ErrUnsupported }

func fdSeek(int, int64, int) (int64, error) { return 0, errors.ErrUnsupported }
