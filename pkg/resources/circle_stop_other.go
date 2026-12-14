//go:build !darwin

package resources

import "errors"

func stopCircleGroup(int) error { return errors.New("unsupported circle platform") }
