//go:build !darwin

package mount

import "errors"

func volumes() ([]volume, error) { return nil, errors.New("Finder mounts require macOS") }
