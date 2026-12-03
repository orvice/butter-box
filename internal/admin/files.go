package admin

import (
	"errors"
	"io"
	"os"
)

// maxConfigBytes caps every configuration file the page reads.
const maxConfigBytes = 1 << 20

var (
	errNotRegular = errors.New("not a regular file")
	errTooLarge   = errors.New("file too large")
)

// readRegular reads a small regular file. It refuses anything else (a FIFO or
// device could block forever), refuses files over max bytes, and never reads
// more than max+1 bytes even if the file grows while it is read. A missing
// file returns an error matching os.ErrNotExist.
func readRegular(path string, max int64) ([]byte, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	if info.Size() > max {
		return nil, errTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errTooLarge
	}
	return data, nil
}
