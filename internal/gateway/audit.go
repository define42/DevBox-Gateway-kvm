package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	auditFilename          = "audit.jsonl"
	auditMaxBytes          = 8 << 20
	auditFailuresPerSecond = 8
)

// Only server-defined actions, outcomes and stages belong here. Actor and
// target come from validated account/VM records. Never include request bodies,
// credentials, cookie values, routing tokens or free-form errors.
type auditEvent struct {
	At      time.Time `json:"time"`
	Event   string    `json:"event"`
	Outcome string    `json:"outcome"`
	Peer    string    `json:"peer,omitempty"`
	Actor   string    `json:"actor,omitempty"`
	Target  string    `json:"target,omitempty"`
	Stage   string    `json:"stage,omitempty"`
	Attempt uint64    `json:"attempt,omitempty"`
	Count   uint64    `json:"count,omitempty"`
}

const (
	auditAdmission = iota
	auditWebLimit
	auditRDPLimit
	auditSuppressed
	auditOverflow
	auditCounterCount
)

// A single writer owns both outputs. A stalled log collector cannot hold a
// socket or a request open. Limit failures before enqueueing so they cannot
// crowd successful logins and administrative actions out of the queue.
type auditLog struct {
	events   chan auditEvent
	done     chan error
	failures atomic.Uint64
	counters [auditCounterCount]atomic.Uint64
}

func (a *auditLog) count(index int) {
	if a != nil {
		a.counters[index].Add(1)
	}
}

func (a *auditLog) record(e auditEvent) {
	if a == nil {
		return
	}
	if e.Outcome == "failure" && a.failures.Add(1) > auditFailuresPerSecond {
		a.count(auditSuppressed)

		return
	}
	e.At = time.Now().UTC()
	select {
	case a.events <- e:
	default:
		a.count(auditOverflow)
	}
}

func (a *auditLog) close() error {
	close(a.events)

	return <-a.done
}

type auditWriter struct {
	path   string
	file   *os.File
	mirror io.Writer
	size   int64
	limit  int64
	failed bool
}

func openAuditLog(dir string, mirror io.Writer, limit int64) (*auditLog, error) {
	if err := checkPrivateDirectory(dir); err != nil {
		return nil, err
	}
	w := &auditWriter{path: filepath.Join(dir, auditFilename), mirror: mirror, limit: limit}
	if err := w.open(); err != nil {
		return nil, err
	}
	a := &auditLog{events: make(chan auditEvent, 256), done: make(chan error, 1)}
	go a.run(w)

	return a, nil
}

func (a *auditLog) run(w *auditWriter) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	summary := time.NewTicker(30 * time.Second)
	defer summary.Stop()
	for {
		select {
		case e, ok := <-a.events:
			if !ok {
				a.summarize(w)
				a.done <- w.close()

				return
			}
			w.write(e)
		case <-tick.C:
			a.failures.Store(0)
		case <-summary.C:
			a.summarize(w)
		}
	}
}

func (a *auditLog) summarize(w *auditWriter) {
	names := [auditCounterCount]string{
		"admission.rejected", "webauthn.limited", "rdp.limited", "audit.suppressed", "audit.dropped",
	}
	for i, name := range names {
		if n := a.counters[i].Swap(0); n > 0 {
			w.write(auditEvent{At: time.Now().UTC(), Event: name, Outcome: "summary", Count: n})
		}
	}
}

func validAuditFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)

	return ok && stat.Nlink == 1 && info.Mode().IsRegular() && info.Mode().Perm() == 0o600 && privateOwned(info)
}

func (w *auditWriter) open() error {
	file, err := openPrivateFile(w.path, os.O_APPEND|os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil || !validAuditFile(info) {
		_ = file.Close()

		return errors.Join(ErrInvalid, err)
	}
	w.file, w.size = file, info.Size()
	// A crash or full filesystem can leave a partial last line. Preserve it in
	// the archive and start a fresh log instead of merging two records.
	if w.size > 0 {
		var last [1]byte
		if _, err := file.ReadAt(last[:], w.size-1); err != nil {
			return errors.Join(err, w.close())
		}
		if last[0] != '\n' {
			w.size = w.limit
		}
	}

	return nil
}

func (w *auditWriter) close() error {
	if w.file == nil {
		return nil
	}
	err := errors.Join(w.file.Sync(), w.file.Close())
	w.file = nil

	return err
}

func (w *auditWriter) append(line []byte) error {
	if w.file == nil {
		if err := w.open(); err != nil {
			return err
		}
	}
	if w.size > w.limit-int64(len(line)) {
		previous := w.path + ".1"
		info, err := os.Lstat(previous)
		if !errors.Is(err, os.ErrNotExist) && (err != nil || !validAuditFile(info)) {
			return errors.Join(ErrInvalid, err)
		}
		if err := w.close(); err != nil {
			return err
		}
		if err := os.Rename(w.path, previous); err != nil {
			return err
		}
		if err := w.open(); err != nil {
			return err
		}
	}
	n, err := w.file.Write(line)
	w.size += int64(n)
	if err != nil && n > 0 {
		w.size = w.limit
	}

	return err
}

func (w *auditWriter) write(event auditEvent) {
	line, err := json.Marshal(event)
	if err == nil {
		line = append(line, '\n')
		fileErr := w.append(line)
		_, mirrorErr := w.mirror.Write(line)
		err = errors.Join(fileErr, mirrorErr)
	}
	if err != nil && !w.failed {
		log.Print("gateway audit output failed, check storage and service logging")
	} else if err == nil && w.failed {
		log.Print("gateway audit output restored")
	}
	w.failed = err != nil
}

// Production always serves through a locked manager. Test backends can inject
// a logger directly without needing a state directory.
func (s *Server) startAudit() error {
	m, ok := s.config.Backend.(*Manager)
	if !ok {
		return nil
	}
	a, err := openAuditLog(m.config.DataDir, os.Stderr, auditMaxBytes)
	if err != nil {
		return fmt.Errorf("open gateway audit log: %w", err)
	}
	s.audit = a

	return nil
}
