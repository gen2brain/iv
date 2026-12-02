package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gen2brain/iv"
)

type frame struct {
	img *iv.Frame
	pts time.Duration
	at  time.Duration
	gen int
}

const maxDrift = 80 * time.Millisecond

// vsyncs estimates the refresh period as the median of the latest present intervals.
type vsyncs struct {
	ring [15]time.Duration
	n    int
}

func (v *vsyncs) add(d time.Duration) time.Duration {
	v.ring[v.n%len(v.ring)] = d
	v.n++

	sorted := slices.Clone(v.ring[:min(v.n, len(v.ring))])
	slices.Sort(sorted)

	return sorted[len(sorted)/2]
}

type seekRequest struct {
	at  time.Duration
	gen int
}

type frames struct {
	ch    chan frame
	pool  chan *iv.Frame
	err   error
	total time.Duration
}

func (f *frames) buffer() *iv.Frame {
	select {
	case b := <-f.pool:
		return b
	default:
	}

	return nil
}

func (f *frames) recycle(b *iv.Frame) {
	if b == nil {
		return
	}

	if b.Unref != nil {
		b.Unref()

		return
	}

	select {
	case f.pool <- b:
	default:
	}
}

func decode(path string, o options, loop bool, out *frames, seeks <-chan seekRequest, quit <-chan struct{}, st *stats) {
	defer close(out.ch)

	src, err := open(path, o)
	if err != nil {
		out.err = err

		return
	}
	defer src.close()

	out.total = src.duration()

	var offset, last time.Duration

	gen := 0

	seek := func(r seekRequest) bool {
		gen, offset = r.gen, 0

		if err := src.seek(r.at); err != nil {
			fmt.Fprintf(os.Stderr, "\ncannot seek: %v\n", err)
		}

		return true
	}

	send := func(f frame) bool {
		select {
		case out.ch <- f:
			return true
		case r := <-seeks:
			out.recycle(f.img)

			return seek(r)
		case <-quit:
			return false
		}
	}

	for {
		select {
		case r := <-seeks:
			if !seek(r) {
				return
			}
		case <-quit:
			return
		default:
		}

		start := time.Now()

		pic, pts, err := src.next()
		if err == io.EOF {
			if loop {
				if err := src.seek(0); err == nil {
					offset += last + time.Second/time.Duration(max(o.fps, 1))

					continue
				}
			}

			if !send(frame{gen: gen}) {
				return
			}

			select {
			case r := <-seeks:
				if !seek(r) {
					return
				}
			case <-quit:
				return
			}

			continue
		}

		if err != nil {
			out.err = err

			return
		}

		var img *iv.Frame

		if pic.direct != nil {
			img = directFrame(pic, o.matrix, o.direct)
		} else {
			img = toFrame(out.buffer(), pic, o.matrix)
			pic.free()
		}

		st.decoded(time.Since(start))

		last = pts

		if !send(frame{img: img, pts: offset + pts, at: pts, gen: gen}) {
			return
		}
	}
}

func play(path string, o options, loop, fullscreen bool) error {
	quit := make(chan struct{})
	out := &frames{ch: make(chan frame, 3), pool: make(chan *iv.Frame, 4)}
	st := &stats{}

	seeks := make(chan seekRequest, 1)

	o.direct = &directMode{}

	go decode(path, o, loop, out, seeks, quit, st)

	first, ok := <-out.ch
	if !ok {
		if out.err != nil {
			return out.err
		}

		return errors.New("no pictures")
	}

	w, h := first.img.Rect.Dx(), first.img.Rect.Dy()
	dw, dh := first.img.Width, first.img.Height

	if !o.quiet {
		fmt.Fprintf(os.Stderr, "%s: %dx%d, shown %dx%d, %d threads\n", filepath.Base(path), w, h, dw, dh, threadsFor(o.threads))
	}

	var sound *audioPlayer

	if !o.noAudio && path != "-" {
		a, af, err := openAudio(path, loop)

		switch {
		case err != nil:
			fmt.Fprintf(os.Stderr, "no sound: %v\n", err)
		case a != nil:
			defer af.Close()
			defer a.close()

			sound = a

			if !o.quiet {
				fmt.Fprintf(os.Stderr, "sound: %d Hz, %d channels, %s\n", a.rate, a.ch, a.driver)
			}
		}
	}

	view, err := iv.New(iv.Options{AppID: "vv", Width: dw, Height: dh})
	if err != nil {
		return err
	}
	defer view.Close()

	_ = view.SetTitle("vv - " + filepath.Base(path))

	if fullscreen {
		_ = view.ToggleFullscreen()
	}

	var (
		closed bool
		paused bool
		step   bool
		cancel context.CancelFunc = func() {}

		cur     = first
		next    *frame
		retired []*iv.Frame
		eof     bool
		gen     int
		resync  bool

		osdUntil = time.Now().Add(2 * time.Second)
	)

	seekTo := func(at time.Duration) {
		gen++

		select {
		case <-seeks:
		default:
		}

		seeks <- seekRequest{at: max(at, 0), gen: gen}

		if sound != nil {
			sound.start(max(at, 0), !paused)
		}

		if next != nil {
			retired = append(retired, next.img)
			next = nil
		}

		eof, resync = false, true
		osdUntil = time.Now().Add(2 * time.Second)

		if paused {
			step = true
		}
	}

	view.SetClosedHandler(func() {
		closed = true
		cancel()
	})

	view.SetKeyPressHandler(func(key int) {
		switch key {
		case iv.KeyEscape, iv.KeyQ:
			closed = true
		case iv.KeySpace:
			paused = !paused
			osdUntil = time.Now().Add(2 * time.Second)

			if sound != nil {
				sound.pause(paused)
			}
		case iv.KeyPeriod:
			step = true
		case iv.KeyF, iv.KeyF11:
			_ = view.ToggleFullscreen()
		case iv.KeyLeft:
			seekTo(cur.at - 5*time.Second)
		case iv.KeyRight:
			seekTo(cur.at + 5*time.Second)
		case iv.KeyDown:
			seekTo(cur.at - time.Minute)
		case iv.KeyUp:
			seekTo(cur.at + time.Minute)
		case iv.KeyHome:
			seekTo(0)
		default:
			return
		}

		cancel()
	})

	terminal := isTerminal(os.Stderr) && !o.quiet
	defer func() {
		close(quit)

		for f := range out.ch {
			out.recycle(f.img)
		}

		if terminal {
			fmt.Fprintln(os.Stderr)
		}
	}()

	var clock, last time.Time

	period := 16 * time.Millisecond
	var intervals vsyncs

	pull := func(wait bool) bool {
		for next == nil {
			if eof {
				return false
			}

			var (
				f  frame
				ok bool
			)

			if wait {
				f, ok = <-out.ch
			} else {
				select {
				case f, ok = <-out.ch:
				default:
					return false
				}
			}

			if !ok {
				eof = true

				if out.err != nil {
					fmt.Fprintf(os.Stderr, "\n%v\n", out.err)
				}

				return false
			}

			if f.gen != gen {
				out.recycle(f.img)

				continue
			}

			if f.img == nil {
				eof = true

				return false
			}

			if resync {
				clock = last.Add(period).Add(-f.pts)
				resync = false
			}

			next = &f
		}

		return true
	}

	advance := func() {
		retired = append(retired, cur.img)
		cur = *next
		next = nil
	}

	annotate := func() {
		cur.img.OSD = nil
		if !paused && time.Now().After(osdUntil) {
			return
		}

		text := clockText(cur.at)
		if out.total > 0 {
			text += " / " + clockText(out.total)
		}

		if paused {
			text += "  paused"
		}

		cur.img.OSD = osdMask(cur.img.Rect.Dx(), cur.img.Rect.Dy(), text)
	}

	present := func() error {
		var ctx context.Context

		ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		annotate()

		if err := view.PresentFrame(ctx, cur.img); err != nil {
			return err
		}

		for _, b := range retired {
			out.recycle(b)
		}

		retired = retired[:0]

		return nil
	}

	idle := func(until time.Time) error {
		var ctx context.Context

		if until.IsZero() {
			ctx, cancel = context.WithCancel(context.Background())
		} else {
			ctx, cancel = context.WithDeadline(context.Background(), until)
		}
		defer cancel()

		annotate()

		return view.Display(ctx, cur.img)
	}

	if err := present(); err != nil {
		return err
	}

	st.shown(false)

	last = time.Now()
	clock = last.Add(-first.pts)
	mark := last

	if sound != nil {
		sound.start(first.at, true)
	}

	for !closed {
		if paused || step {
			pausedAt := time.Now()

			for paused && !closed && !step {
				if err := idle(time.Time{}); err != nil {
					return err
				}
			}

			if step && pull(true) {
				step = false
				paused = true

				advance()

				if err := present(); err != nil {
					return err
				}

				st.shown(false)
			}

			step = false
			clock = clock.Add(time.Since(pausedAt))
			last = time.Now()

			continue
		}

		target := last.Add(period + period/2)

		snapped := false
		if sound != nil && !resync {
			if t, ok := sound.position(); ok {
				audio := time.Now().Add(-t)
				if drift := audio.Sub(clock); drift > maxDrift || drift < -maxDrift {
					clock, snapped = audio, true
				} else {
					clock = clock.Add(drift / 16)
				}
			}
		}

		fresh := false

		for pull(false) && !clock.Add(next.pts).After(target) {
			if fresh && !snapped {
				st.shown(true)
			}

			advance()

			fresh = true
		}

		if eof && next == nil && !fresh {
			end, ended := max(out.total, cur.pts+period), true

			if sound != nil && sound.err.Load() == nil {
				var t time.Duration

				t, ended = sound.end()
				end = max(end, t)
			}

			now := time.Now()
			until := clock.Add(end)

			if ended && !now.Before(until) {
				closed = true

				continue
			}

			if !ended || until.Sub(now) > 100*time.Millisecond {
				until = now.Add(100 * time.Millisecond)
			}

			if err := idle(until); err != nil {
				return err
			}

			continue
		}

		if err := present(); err != nil {
			return err
		}

		if fresh {
			st.shown(false)
		}

		now := time.Now()
		if d := now.Sub(last); d > 2*time.Millisecond && d < 100*time.Millisecond {
			if intervals.n >= len(intervals.ring) && d > period*3/2 {
				st.missed()
			}
			period = intervals.add(d)
		}

		last = now

		if terminal && now.Sub(mark) >= time.Second {
			fmt.Fprintf(os.Stderr, "\r%v  %s  vsync %v  %s %s\x1b[K", cur.at.Round(100*time.Millisecond), st.report(now.Sub(mark)),
				period.Round(10*time.Microsecond), view.Driver(), view.FramePath())
			st.reset()
			mark = now
		}
	}

	return nil
}
