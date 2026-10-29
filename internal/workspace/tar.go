package workspace

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"time"
)

func writeTarGz(w io.Writer, write func(tw *tar.Writer) error) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	if err := write(tw); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func writeEntry(tw *tar.Writer, name string, content []byte) error {
	if err := tw.WriteHeader(fileHeader(name, "100644", int64(len(content)))); err != nil {
		return err
	}
	_, err := tw.Write(content)
	return err
}

func fileHeader(name, mode string, size int64) *tar.Header {
	perm := int64(0o644)
	if mode == "100755" {
		perm = 0o755
	}
	return &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: perm, Size: size, ModTime: time.Unix(0, 0)}
}
