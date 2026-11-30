package main

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/gen2brain/iv"
)

type stats struct {
	mu        sync.Mutex
	decodedN  int
	decodeDur time.Duration
	shownN    int
	dropped   int
	total     int
	late      int
}

func (s *stats) decoded(d time.Duration) {
	s.mu.Lock()
	s.decodedN++
	s.decodeDur += d
	s.mu.Unlock()
}

func (s *stats) shown(dropped bool) {
	s.mu.Lock()
	if dropped {
		s.dropped++
		s.total++
	} else {
		s.shownN++
	}
	s.mu.Unlock()
}

func (s *stats) missed() {
	s.mu.Lock()
	s.late++
	s.mu.Unlock()
}

func (s *stats) report(since time.Duration) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	per := time.Duration(0)
	if s.decodedN > 0 {
		per = s.decodeDur / time.Duration(s.decodedN)
	}

	sec := since.Seconds()
	line := fmt.Sprintf("decoded %6.1f fps  shown %6.1f fps  dropped %d (%d total)  late %d  %v per frame",
		float64(s.decodedN)/sec, float64(s.shownN)/sec, s.dropped, s.total, s.late, per.Round(10*time.Microsecond))

	return line
}

func (s *stats) reset() {
	s.mu.Lock()
	s.decodedN, s.decodeDur, s.shownN, s.dropped, s.late = 0, 0, 0, 0, 0
	s.mu.Unlock()
}

func bench(path string, o options) error {
	src, err := open(path, o)
	if err != nil {
		return err
	}
	defer src.close()

	var (
		f      *iv.Frame
		n      int
		pixels int
	)

	start := time.Now()

	for {
		pic, _, err := src.next()
		if err == io.EOF {
			break
		}

		if err != nil {
			return err
		}

		f = toFrame(f, pic, o.matrix)
		pixels += pic.cropW * pic.cropH
		pic.free()
		n++
	}

	d := time.Since(start)
	fmt.Printf("%d frames in %v: %.1f fps, %.1f Mpixel/s\n", n, d.Round(time.Millisecond),
		float64(n)/d.Seconds(), float64(pixels)/d.Seconds()/1e6)

	return nil
}
