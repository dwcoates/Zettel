package run

import (
	"context"
	"io"

	"zettel/logging/kernelevent"
)

// tail hands a unit's output to Spec.Output as the unit writes it. The kernel
// wakes it at each write to the output file, so it polls nothing and the unit
// does no work for it.
//
// A tail that cannot follow says so and stops: the unit's verdict and tests
// are read from the whole output once it has exited, so only the reports made
// while it ran are lost.
type tail struct {
	file   io.ReaderAt
	off    int64
	id     string
	log    *Log
	out    func([]byte)
	watch  *kernelevent.Watch
	cancel context.CancelFunc
	done   chan struct{}
	broken bool
	buf    []byte
}

// startTail follows the file at path, which FILE reads, from its start. It is
// called while path still names the file: the watch holds the file itself
// from then on.
func startTail(id, path string, file io.ReaderAt, log *Log, out func([]byte)) *tail {
	t := &tail{file: file, id: id, log: log, out: out, done: make(chan struct{}), buf: make([]byte, 32<<10)}
	watch, err := kernelevent.NewWatch()
	if err == nil {
		if _, err = watch.Add(path); err != nil {
			watch.Close()
		}
	}
	if err != nil {
		log.Errorf("unit %s: its output cannot be watched, so no test of it is reported before it ends: %v", id, err)
		t.broken = true
		close(t.done)
		return t
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.watch, t.cancel = watch, cancel
	go t.follow(ctx)
	return t
}

func (t *tail) follow(ctx context.Context) {
	defer close(t.done)
	for {
		if !t.read() {
			return
		}
		if _, err := t.watch.Wait(ctx); err != nil {
			if ctx.Err() == nil {
				t.log.Errorf("unit %s: the watch of its output failed, so its remaining tests are reported when it ends: %v", t.id, err)
			}
			return
		}
	}
}

// read hands on everything written since the last read. It moves no file
// offset, which the writing processes share.
func (t *tail) read() bool {
	for {
		n, err := t.file.ReadAt(t.buf, t.off)
		if n > 0 {
			t.off += int64(n)
			t.out(t.buf[:n])
		}
		switch {
		case err == io.EOF:
			return true
		case err != nil:
			t.log.Errorf("unit %s: its output could not be read at byte %d while it ran, so its remaining tests are reported when it ends: %v", t.id, t.off, err)
			t.broken = true
			return false
		}
	}
}

// stop ends the tail of a unit that has exited: nothing reads or calls out
// once it returns, and everything written by now has been handed on.
func (t *tail) stop() {
	if t.cancel != nil {
		t.cancel()
	}
	<-t.done
	if !t.broken {
		t.read()
	}
	if t.watch != nil {
		t.watch.Close()
	}
}
