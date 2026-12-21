package main

import (
	"bytes"
	"compress/gzip"

	"github.com/d7z-team/mini-go/tooling/fileoutput"
)

func writeGeneratedGzip(path string, data []byte) error {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(data); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return writeGeneratedFile(path, compressed.Bytes())
}

func writeGeneratedFile(path string, data []byte) error {
	return fileoutput.WriteBatch(0o644, fileoutput.File{Path: path, Data: data})
}
