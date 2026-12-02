package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/adrg/xdg"
	"go.senan.xyz/flagconf"
)

var appName = filepath.Base(os.Args[0])

type options struct {
	threads int
	fps     float64
	fpsSet  bool
	matrix  string
	noAudio bool
	quiet   bool
	hwdec   bool
	direct  *directMode
}

func main() {
	runtime.LockOSThread()

	var (
		o          options
		loop       bool
		fullscreen bool
		benchmark  bool
	)

	flag.IntVar(&o.threads, "threads", 0, "Decoder threads, 0 is one less than GOMAXPROCS, 1 is serial [VV_THREADS].")
	flag.Float64Var(&o.fps, "fps", 25, "Frame rate of raw Annex B streams that do not signal one [VV_FPS].")
	flag.StringVar(&o.matrix, "matrix", "auto", "Color matrix: auto (from the stream), 601, 709 or 2020 [VV_MATRIX].")
	flag.BoolVar(&loop, "loop", false, "Play in a loop [VV_LOOP].")
	flag.BoolVar(&fullscreen, "fullscreen", false, "Start in fullscreen [VV_FULLSCREEN].")
	flag.BoolVar(&o.noAudio, "noaudio", false, "Play without sound [VV_NOAUDIO].")
	flag.BoolVar(&o.hwdec, "hwdec", false, "Decode with the hardware where it can [VV_HWDEC].")
	flag.BoolVar(&o.quiet, "quiet", false, "Do not print the playback status [VV_QUIET].")
	flag.BoolVar(&benchmark, "bench", false, "Decode and convert as fast as possible, without display [VV_BENCH].")

	flag.Usage = func() {
		color := useColor(os.Stderr)

		stderrf("%s %s [<flags>] file|-\n", colorize(color, colorBold, "Usage:"), appName)
		order := []string{"threads", "fps", "matrix", "loop", "fullscreen", "noaudio", "hwdec", "quiet", "bench"}

		for _, name := range order {
			f := flag.Lookup(name)
			if f != nil {
				stderrf("  %s\n    \t%v (default %q)\n", colorize(color, colorCyan, "--"+f.Name), f.Usage, f.DefValue)
			}
		}
	}

	flag.Parse()
	_ = flagconf.ParseEnv()
	_ = flagconf.ParseConfig(filepath.Join(xdg.ConfigHome, appName, "config"))

	flag.Visit(func(f *flag.Flag) {
		if f.Name == "fps" {
			o.fpsSet = true
		}
	})

	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}

	path := flag.Arg(0)

	if benchmark {
		if err := bench(path, o); err != nil {
			stderr(err)
			os.Exit(1)
		}

		return
	}

	if err := play(path, o, loop, fullscreen); err != nil {
		stderr(err)
		os.Exit(1)
	}
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	if err != nil {
		return false
	}

	return st.Mode()&os.ModeCharDevice != 0
}

const (
	colorBold = "\033[1m"
	colorCyan = "\033[36m"
)

func useColor(f *os.File) bool {
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return false
	}

	return isTerminal(f)
}

func colorize(on bool, code, s string) string {
	if !on {
		return s
	}

	return code + s + "\033[0m"
}

func stderr(a ...any) {
	_, _ = fmt.Fprintln(os.Stderr, a...)
}

func stderrf(format string, a ...any) {
	_, _ = fmt.Fprintf(os.Stderr, format, a...)
}
