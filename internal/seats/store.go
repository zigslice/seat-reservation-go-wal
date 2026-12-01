package seats

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"sync"
	"syscall"
)

// Store serializes mutation, random sampling and journal appends. No seat is
// reserved by sampling; concurrent browsers may select the same seat.
type Store struct {
	Mu        sync.Mutex
	flushMu   sync.Mutex
	Owners    []uint64
	Free, Pos []uint32
	Names     map[uint32]string
	file      *os.File
	syncFile  func() error
	writer    *bufio.Writer
	Err       error
}

func Open(n int, path string) (*Store, error) {
	if n < 1 || n > 99999999 {
		return nil, errors.New("seats must be 1..99999999")
	}
	s := &Store{Owners: make([]uint64, n+1), Free: make([]uint32, n), Pos: make([]uint32, n+1), Names: make(map[uint32]string)}
	for i := 1; i <= n; i++ {
		s.Free[i-1] = uint32(i)
		s.Pos[i] = uint32(i - 1)
	}
	if path == "" {
		return s, nil
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	s.file = f
	s.syncFile = f.Sync
	fail := func(e error) (*Store, error) { f.Close(); return nil, e }
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		return fail(e)
	}
	info, e := f.Stat()
	if e != nil {
		return fail(e)
	}
	header := make([]byte, 16)
	copy(header, []byte("SEATWAL1"))
	binary.LittleEndian.PutUint64(header[8:], uint64(n))
	if info.Size() == 0 {
		if _, e = f.Write(header); e != nil {
			return fail(e)
		}
		if e = f.Sync(); e != nil {
			return fail(e)
		}
	} else {
		got := make([]byte, 16)
		if _, e = io.ReadFull(f, got); e != nil {
			return fail(e)
		}
		if string(got) != string(header) {
			return fail(errors.New("journal header or seat count mismatch"))
		}
		reader := bufio.NewReaderSize(f, 1<<20)
		offset := int64(16)
		for {
			var rec [16]byte
			_, e = io.ReadFull(reader, rec[:])
			if e == io.EOF {
				break
			}
			if e == io.ErrUnexpectedEOF {
				if e = f.Truncate(offset); e != nil {
					return fail(e)
				}
				break
			}
			if e != nil {
				return fail(e)
			}
			id := binary.LittleEndian.Uint32(rec[:4])
			owner := binary.LittleEndian.Uint64(rec[4:12])
			length := binary.LittleEndian.Uint32(rec[12:])
			if id == 0 || int(id) > n || owner == 0 || length > 256 || s.Owners[id] != 0 {
				return fail(fmt.Errorf("invalid journal at %d", offset))
			}
			name := make([]byte, length)
			if _, e = io.ReadFull(reader, name); e == io.EOF || e == io.ErrUnexpectedEOF {
				if e = f.Truncate(offset); e != nil {
					return fail(e)
				}
				break
			}
			if e != nil {
				return fail(e)
			}
			s.take(id, owner, string(name))
			offset += 16 + int64(length)
		}
	}
	if _, e = f.Seek(0, io.SeekEnd); e != nil {
		return fail(e)
	}
	s.writer = bufio.NewWriterSize(f, 1<<20)
	return s, nil
}
func (s *Store) take(id uint32, owner uint64, name string) {
	p := s.Pos[id]
	last := s.Free[len(s.Free)-1]
	s.Free[p] = last
	s.Pos[last] = p
	s.Free = s.Free[:len(s.Free)-1]
	s.Owners[id] = owner
	if owner == ^uint64(0) {
		s.Names[id] = name
	}
}

// Lock requires Mu. Journal append precedes publishing state; any I/O failure
// makes further writes fail closed. Canonical userN names use exact numeric owners without storing redundant strings.
func (s *Store) Lock(id uint32, owner uint64, name string) int {
	if id == 0 || int(id) >= len(s.Owners) {
		return 404
	}
	if s.Err != nil {
		return 503
	}
	old := s.Owners[id]
	if old != 0 {
		if owner != 0 && old == owner && (owner < ^uint64(0)-1 || owner == ^uint64(0) && s.Names[id] == name) {
			return 200
		}
		return 409
	}
	if s.writer != nil {
		var rec [16]byte
		binary.LittleEndian.PutUint32(rec[:4], id)
		binary.LittleEndian.PutUint64(rec[4:12], owner)
		binary.LittleEndian.PutUint32(rec[12:], uint32(len(name)))
		_, s.Err = s.writer.Write(rec[:])
		if s.Err == nil && name != "" {
			_, s.Err = s.writer.WriteString(name)
		}
		if s.Err != nil {
			return 503
		}
	}
	s.take(id, owner, name)
	return 200
}
func (s *Store) Sample(n int) []uint32 {
	out := make([]uint32, 0, n)
	if len(s.Free) == 0 {
		return out
	}
	for i := 0; i < n; i++ {
		out = append(out, s.Free[rand.IntN(len(s.Free))])
	}
	return out
}

// Flush serializes flushers, but never holds the seat mutex during fsync.
// Appends may continue while a previous group reaches stable storage.
func (s *Store) Flush(syncDisk bool) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.Mu.Lock()
	if s.Err != nil {
		e := s.Err
		s.Mu.Unlock()
		return e
	}
	if s.writer == nil {
		s.Mu.Unlock()
		return nil
	}
	s.Err = s.writer.Flush()
	e := s.Err
	s.Mu.Unlock()
	if e == nil && syncDisk {
		e = s.syncFile()
	}
	s.Mu.Lock()
	if e != nil && s.Err == nil {
		s.Err = e
	}
	result := s.Err
	s.Mu.Unlock()
	return result
}

func (s *Store) Close() error {
	e := s.Flush(true)
	if s.file != nil {
		if ce := s.file.Close(); e == nil {
			e = ce
		}
	}
	return e
}
func (s *Store) Audit() map[string]any {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	bits := make([]byte, (len(s.Owners)-1+7)/8)
	occupied := 0
	for id, owner := range s.Owners {
		if id > 0 && owner != 0 {
			bits[(id-1)/8] |= 1 << ((id - 1) % 8)
			occupied++
		}
	}
	sum := sha256.Sum256(bits)
	return map[string]any{"total": len(s.Owners) - 1, "occupied": occupied, "free": len(s.Free), "bitmap_sha256": hex.EncodeToString(sum[:]), "journal_error": fmt.Sprint(s.Err)}
}
