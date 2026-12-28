package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"
)

// span is a part of a disk that is read from somewhere better than the disk
// itself: from the frozen copy of the volume that lies there.
type span struct {
	at, size int64
	src      io.ReaderAt
	used     func(cluster int64) bool // nil: read all
	cluster  int64
}

// diskImage reads a whole disk from start to end. Free space comes out as
// zeros, which take no room in the backup.
type diskImage struct {
	raw   io.ReaderAt
	size  int64
	spans []span
	pos   int64
	buf   []byte // read from the source and not given out yet
	mem   []byte
}

const imageStep = 1 << 20

func newImage(raw io.ReaderAt, size int64, spans []span) (*diskImage, error) {
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.at, b.at) })
	end := int64(0)
	for _, s := range spans {
		if s.at < end || s.size <= 0 || s.at+s.size > size || s.used != nil && (s.cluster <= 0 || s.cluster > imageStep || imageStep%s.cluster != 0) {
			return nil, errors.New("the volumes on this disk are not clear")
		}
		end = s.at + s.size
	}
	return &diskImage{raw: raw, size: size, spans: spans, mem: make([]byte, imageStep)}, nil
}

func (d *diskImage) Read(p []byte) (int, error) {
	if len(d.buf) == 0 {
		if d.pos >= d.size {
			return 0, io.EOF
		}
		if err := d.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}

// fill reads up to one step, never across the edge of a span.
func (d *diskImage) fill() error {
	n := min(imageStep, d.size-d.pos)
	var in *span
	for i := range d.spans {
		s := &d.spans[i]
		if d.pos >= s.at && d.pos < s.at+s.size {
			in, n = s, min(n, s.at+s.size-d.pos)
			break
		}
		if s.at > d.pos {
			n = min(n, s.at-d.pos)
			break
		}
	}
	b := d.mem[:n]
	if in == nil {
		if err := full(d.raw, b, d.pos); err != nil {
			return fmt.Errorf("disk at %d: %w", d.pos, err)
		}
	} else if err := in.read(b, d.pos-in.at); err != nil {
		return fmt.Errorf("volume at %d: %w", d.pos, err)
	}
	d.pos += n
	d.buf = b
	return nil
}

func (s *span) read(b []byte, off int64) error {
	if s.used == nil {
		return full(s.src, b, off)
	}
	clear(b)
	// Neighbours that are in use are read at once.
	for i := int64(0); i < int64(len(b)); {
		c := (off + i) / s.cluster
		e := min(int64(len(b)), (c+1)*s.cluster-off)
		if !s.used(c) {
			i = e
			continue
		}
		for e < int64(len(b)) && s.used((off+e)/s.cluster) {
			e = min(int64(len(b)), e+s.cluster)
		}
		if err := full(s.src, b[i:e], off+i); err != nil {
			return err
		}
		i = e
	}
	return nil
}

func full(r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// counter follows an image on its way into restic. For restic the end of the
// data is the end of the disk, so after an error it must not see an end: the
// run is broken off first.
type counter struct {
	r    io.Reader
	n    int64
	at   func(int64)
	stop func()
	err  error
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.at != nil {
		c.at(c.n)
	}
	if err != nil && err != io.EOF {
		c.err = err
		c.stop()
		time.Sleep(15 * time.Second)
	}
	return n, err
}

// image stores a stream as one file.
func (j *job) image(in io.Reader, from, span float64, total int64, name string, tags ...string) error {
	ctx, stop := context.WithCancel(j.ctx)
	defer stop()
	k := *j
	k.ctx = ctx
	c := &counter{r: in, stop: stop, at: func(n int64) {
		if total > 0 {
			j.prog(from+span*float64(n)/float64(total), n, total)
		}
	}}
	k.prog = func(float64, int64, int64) {}
	a := []string{}
	for _, t := range tags {
		a = append(a, "--tag", t)
	}
	err := k.save(c, 0, 0, append(a, "--stdin", "--stdin-filename", name)...)
	j.run, j.warn = k.run, k.warn
	if c.err != nil {
		return c.err
	}
	if err == nil && total > 0 && c.n != total {
		return fmt.Errorf("only %d of %d bytes", c.n, total)
	}
	return err
}
