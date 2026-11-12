package osm

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/edsrzf/mmap-go"
)

// Temporary data lives in files under one directory and is read back through
// memory maps. The operating system pages these files in and out as needed,
// so they do not count against the Go heap and do not force swapping.

const nodeRecSize = 16 // int64 id, int32 lat, int32 lon (degrees * 1e7), little endian

// sampleEvery is the spacing of the in-memory index over node files. A lookup
// searches the index, then one block of this many records.
const sampleEvery = 256

// nodeWriter appends node records to a file. Records must arrive in ID order,
// as PBF files store them.
type nodeWriter struct {
	f       *os.File
	w       *bufio.Writer
	n       int
	last    int64
	samples []int64
	buf     [nodeRecSize]byte
}

func newNodeWriter(path string) (*nodeWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &nodeWriter{f: f, w: bufio.NewWriterSize(f, 1<<20), last: -1}, nil
}

func (w *nodeWriter) add(id int64, lat, lon int32) error {
	if id <= w.last {
		return fmt.Errorf("node %d follows %d: PBF nodes must be sorted by ID", id, w.last)
	}
	w.last = id
	if w.n%sampleEvery == 0 {
		w.samples = append(w.samples, id)
	}
	binary.LittleEndian.PutUint64(w.buf[0:], uint64(id))
	binary.LittleEndian.PutUint32(w.buf[8:], uint32(lat))
	binary.LittleEndian.PutUint32(w.buf[12:], uint32(lon))
	_, err := w.w.Write(w.buf[:])
	w.n++
	return err
}

// close flushes the file and maps it for reading.
func (w *nodeWriter) close() (*nodeFile, error) {
	if err := w.w.Flush(); err != nil {
		return nil, err
	}
	if err := w.f.Close(); err != nil {
		return nil, err
	}
	nf, err := openNodeFile(w.f.Name(), w.n)
	if err != nil {
		return nil, err
	}
	nf.samples = w.samples
	return nf, nil
}

// nodeFile is a memory-mapped, ID-sorted array of node records.
type nodeFile struct {
	path    string
	m       mmap.MMap
	f       *os.File
	n       int
	samples []int64 // every sampleEvery-th node ID
}

func openNodeFile(path string, n int) (*nodeFile, error) {
	if n == 0 {
		return &nodeFile{path: path}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	m, err := mmap.Map(f, mmap.RDONLY, 0)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &nodeFile{path: path, m: m, f: f, n: n}, nil
}

func (nf *nodeFile) close() error {
	var errs []error
	if nf.m != nil {
		errs = append(errs, nf.m.Unmap())
	}
	if nf.f != nil {
		errs = append(errs, nf.f.Close())
	}
	return errors.Join(errs...)
}

func (nf *nodeFile) idAt(i int) int64 {
	return int64(binary.LittleEndian.Uint64(nf.m[i*nodeRecSize:]))
}

// coordsAt returns the latitude and longitude of record i in degrees * 1e7.
func (nf *nodeFile) coordsAt(i int) (lat, lon int32) {
	b := nf.m[i*nodeRecSize+8:]
	return int32(binary.LittleEndian.Uint32(b)), int32(binary.LittleEndian.Uint32(b[4:]))
}

// find returns the record index of id, or false. It searches the sample index
// in memory, then a single block of the file.
func (nf *nodeFile) find(id int64) (int, bool) {
	if nf.n == 0 {
		return 0, false
	}
	b := sort.Search(len(nf.samples), func(k int) bool { return nf.samples[k] > id }) - 1
	if b < 0 {
		return 0, false
	}
	lo := b * sampleEvery
	hi := min(lo+sampleEvery, nf.n) - 1
	for lo <= hi {
		mid := lo + (hi-lo)/2
		switch v := nf.idAt(mid); {
		case v == id:
			return mid, true
		case v < id:
			lo = mid + 1
		default:
			hi = mid - 1
		}
	}
	return 0, false
}

// nodeSet is the set of node files for all inputs. A later input takes
// precedence when the same node appears in more than one file.
type nodeSet struct {
	files []*nodeFile
}

func (s *nodeSet) add(nf *nodeFile) {
	s.files = append(s.files, nf)
}

// lookup returns the coordinates of node id, in degrees * 1e7.
func (s *nodeSet) lookup(id int64) (lat, lon int32, ok bool) {
	for i := len(s.files) - 1; i >= 0; i-- {
		nf := s.files[i]
		if idx, found := nf.find(id); found {
			lat, lon = nf.coordsAt(idx)
			return lat, lon, true
		}
	}
	return 0, 0, false
}

// bytes returns the size of the node records in all files.
func (s *nodeSet) bytes() int64 {
	var n int64
	for _, nf := range s.files {
		n += int64(nf.n) * nodeRecSize
	}
	return n
}

// release closes the node files and deletes them. Ways are resolved while they
// are read, so once every input's ways are read the nodes are no longer needed,
// and their disk space is returned before the tiles are written.
func (s *nodeSet) release() error {
	var errs []error
	for _, nf := range s.files {
		errs = append(errs, nf.close(), os.Remove(nf.path))
	}
	s.files = nil
	return errors.Join(errs...)
}

func (s *nodeSet) close() error {
	var errs []error
	for _, nf := range s.files {
		errs = append(errs, nf.close())
	}
	return errors.Join(errs...)
}

// int64Writer appends little-endian int64 values to a file.
type int64Writer struct {
	f *os.File
	w *bufio.Writer
	n uint64
	b [8]byte
}

func newInt64Writer(path string) (*int64Writer, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &int64Writer{f: f, w: bufio.NewWriterSize(f, 1<<20)}, nil
}

func (w *int64Writer) add(v int64) error {
	binary.LittleEndian.PutUint64(w.b[:], uint64(v))
	_, err := w.w.Write(w.b[:])
	w.n++
	return err
}

// addBytes appends already-encoded values: len(b)/8 of them.
func (w *int64Writer) addBytes(b []byte) error {
	_, err := w.w.Write(b)
	w.n += uint64(len(b) / 8)
	return err
}

func (w *int64Writer) close() error {
	if err := w.w.Flush(); err != nil {
		return err
	}
	return w.f.Close()
}

// tempFiles creates a working directory for one conversion and removes it on cleanup.
func tempFiles(parent string) (string, func(), error) {
	dir, err := os.MkdirTemp(parent, "mmg-create-")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { os.RemoveAll(dir) }, nil
}

func tempPath(dir, name string) string {
	return filepath.Join(dir, name)
}
