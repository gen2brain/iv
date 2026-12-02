## vv

Small and simple video player, built on the [iv](../../) library. Every decoder is pure Go.

Pictures of 8 to 16 bits in 4:2:0, 4:2:2 or 4:4:4 are shown with the stream's color matrix and range.
Raw H.264 and HEVC Annex B streams are read from a file or from stdin (`-`).

Sound goes to PulseAudio, else ALSA (Linux), OSS (FreeBSD), Core Audio (macOS) and WASAPI (Windows).
Without a sound device the video plays silently.

With `--hwdec`, H.264, HEVC, VP9 and AV1 are decoded by the hardware: V4L2 (Linux), VideoToolbox (macOS), Direct3D 11 (Windows),
and VA-API in a build with `-tags vaapi`. The decoded pictures go to the display without a copy where it can take them.
Anything the hardware cannot decode plays in software.

### Installation

`CGO_ENABLED=0 go install github.com/gen2brain/iv/cmd/vv@latest`

For VA-API on Linux, build with `-tags vaapi`: that binary loads libva at run time and needs glibc. The release binaries are static and decode with V4L2 instead.

Or download the latest binaries from the [releases](https://github.com/gen2brain/iv/releases).

### Keybindings

*Pause*
* `Space`

*Step one frame (pauses)*
* `.`

*Seek 5 seconds back / forward*
* `Left` / `Right`

*Seek 1 minute back / forward*
* `Down` / `Up`

*Go to the start*
* `Home`

*Toggle Fullscreen*
* `f` / `F11`

*Quit*
* `q` / `Escape`

### Usage
```
Usage: vv [<flags>] file|-
  --threads
    	Decoder threads, 0 is one less than GOMAXPROCS, 1 is serial [VV_THREADS]. (default "0")
  --fps
    	Frame rate of raw Annex B streams that do not signal one [VV_FPS]. (default "25")
  --matrix
    	Color matrix: auto (from the stream), 601, 709 or 2020 [VV_MATRIX]. (default "auto")
  --loop
    	Play in a loop [VV_LOOP]. (default "false")
  --fullscreen
    	Start in fullscreen [VV_FULLSCREEN]. (default "false")
  --noaudio
    	Play without sound [VV_NOAUDIO]. (default "false")
  --hwdec
    	Decode with the hardware where it can [VV_HWDEC]. (default "false")
  --quiet
    	Do not print the playback status [VV_QUIET]. (default "false")
  --bench
    	Decode and convert as fast as possible, without display [VV_BENCH]. (default "false")
```

In a terminal, vv prints the position, frame rates, drops and the frame path once per second; `--quiet` turns it off.
To use a config file, create file `$XDG_CONFIG_HOME/vv/config`, one flag per line (e.g. `loop true`).
