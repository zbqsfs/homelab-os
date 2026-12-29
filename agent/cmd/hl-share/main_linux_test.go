package main

import (
	"errors"
	"testing"

	"homelab-agent/internal/testshare"
)

func TestShareRequiresExplicitLocation(t *testing.T) {
	for _, tc := range []struct {
		op   string
		args []string
	}{
		{"list", nil},
		{"upload", []string{"-name", "data"}},
		{"rename", []string{"-name", "data", "-version", "sample", "-to", "other"}},
		{"trash", []string{"-name", "data", "-version", "sample", "-confirm", "wrong"}},
		{"restore", []string{"-id", "some", "-version", "sample"}},
		{"download", []string{"-name", "data", "-version", "sample"}},
	} {
		if _, err := run(tc.op, tc.args); !errors.Is(err, testshare.ErrMount) {
			t.Errorf("%s accepted a default location: %v", tc.op, err)
		}
	}
}

func TestShareRejectsAmbiguousOperations(t *testing.T) {
	for _, tc := range []struct {
		op   string
		args []string
	}{
		{"delete", nil},
		{"list", []string{"-dir", "hl-test-one", "-dir", "hl-test-two"}},
		{"rename", []string{"-name", "data", "-to", "other"}},
		{"upload", []string{"-name", "data", "-confirm", "overwrite"}},
		{"trash", []string{"-name", "data", "-confirm", "yes"}},
		{"restore", []string{"-id", "id", "-name", "data", "-version", "sample"}},
		{"download", []string{"-name", "data", "-version", "sample", "/tmp/path"}},
	} {
		if _, err := run(tc.op, tc.args); !errors.Is(err, testshare.ErrArguments) {
			t.Errorf("accepted ambiguous arguments for %s: %v", tc.op, err)
		}
	}
}
