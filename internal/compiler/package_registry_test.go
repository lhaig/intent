package compiler

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryArchiveRejectsUnsafeEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{
		{"../outside", 0644},
		{".git/config", 0644},
		{"symlink", os.ModeSymlink | 0777},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data bytes.Buffer
			archive := zip.NewWriter(&data)
			header := &zip.FileHeader{Name: tc.name}
			header.SetMode(tc.mode)
			entry, err := archive.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write([]byte("outside")); err != nil {
				t.Fatal(err)
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			if err := unpackRegistryArchive(data.Bytes(), filepath.Join(root, "package")); err == nil {
				t.Fatal("expected an unsafe archive entry to be rejected")
			}
			if _, err := os.Lstat(filepath.Join(root, "outside")); !os.IsNotExist(err) {
				t.Fatalf("extraction wrote outside the package: %v", err)
			}
		})
	}
}
