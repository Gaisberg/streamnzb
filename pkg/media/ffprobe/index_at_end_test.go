package ffprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The quick probe reads from a pipe, except an MP4 with its index at the end:
// on a pipe ffprobe would read the whole file to find it.
func TestQuickProbeCanSeekWhenTheIndexIsAtTheEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake probe binary is a shell script")
	}
	dir := t.TempDir()
	bin, record := filepath.Join(dir, "ffprobe"), filepath.Join(dir, "input")
	script := `#!/bin/sh
for a in "$@"; do last="$a"; done
echo "$last" > "$FFPROBE_RECORD"
if [ "$last" = "pipe:0" ]; then head -c 8 >> "$FFPROBE_RECORD"; cat > /dev/null; fi
printf '{"streams":[{"codec_type":"video","codec_name":"h264","width":1280,"height":720}],"format":{"duration":"10.0"}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFPROBE_RECORD", record)

	mp4 := func(second string) []byte {
		data := make([]byte, 1<<20)
		binary.BigEndian.PutUint32(data, 32)
		copy(data[4:], "ftyp")
		binary.BigEndian.PutUint32(data[32:], 1<<19)
		copy(data[36:], second)
		return data
	}
	for _, c := range []struct {
		name string
		data []byte
		pipe bool
	}{
		{"index at the end", mp4("mdat"), false},
		{"index first", mp4("moov"), true},
		{"not an MP4", bytes.Repeat([]byte("mkv!"), 1<<18), true},
	} {
		if _, err := ProbeStreamWithOptions(context.Background(), bytes.NewReader(c.data), bin, ProbeOptions{QuickHeader: true}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		want := append([]byte("pipe:0\n"), c.data[:8]...) // from the first byte
		if c.pipe && !bytes.Equal(got, want) {
			t.Errorf("%s: probed %q, want the whole stream on a pipe", c.name, got)
		}
		if !c.pipe && !bytes.HasPrefix(got, []byte("http://127.0.0.1:")) {
			t.Errorf("%s: probed %q, want the seekable server", c.name, got)
		}
	}
}
