package profileexport

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func validPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "\\:\x00\r\n") && filepath.IsLocal(filepath.FromSlash(name))
}

func within(root, name string) bool {
	relative, err := filepath.Rel(root, name)
	return err == nil && filepath.IsLocal(relative)
}

func destination(src source, output string) (string, error) {
	if output == "" || slices.Contains(strings.FieldsFunc(output, func(char rune) bool { return char == '/' || char == '\\' }), "..") {
		return "", errors.New("choose a new output path without parent traversal")
	}
	abs, err := filepath.Abs(output)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	name := filepath.Join(parent, filepath.Base(abs))
	for _, root := range []string{src.home, src.kb, src.extensions, src.memory} {
		if within(root, abs) || within(abs, root) || within(root, name) || within(name, root) {
			return "", errors.New("output overlaps a profile source")
		}
	}
	if _, err := os.Lstat(name); err == nil {
		return "", fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return name, nil
}

type writeFile func(string, []byte) error

func publish(output, format string, build func(writeFile) error) error {
	parent := filepath.Dir(output)
	if format == "dir" {
		stage, err := os.MkdirTemp(parent, ".profile-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		err = build(func(name string, data []byte) error {
			file := filepath.Join(stage, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				return err
			}
			return os.WriteFile(file, data, 0600)
		})
		if err != nil {
			return err
		}
		return os.Rename(stage, output)
	}
	file, err := os.CreateTemp(parent, ".profile-*.tar.gz")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	compressed := gzip.NewWriter(file)
	archive := tar.NewWriter(compressed)
	dirs := make(map[string]bool)
	err = build(func(name string, data []byte) error {
		for index, char := range name {
			if char != '/' || dirs[name[:index]] {
				continue
			}
			dirs[name[:index]] = true
			if err := archive.WriteHeader(&tar.Header{Name: name[:index+1], Typeflag: tar.TypeDir, Mode: 0700}); err != nil {
				return err
			}
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err := archive.Write(data)
		return err
	})
	if err := errors.Join(err, archive.Close(), compressed.Close(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), output)
}
