package unpack

import (
	"bytes"
	"context"
	"io"
	"testing"
)

// playbackWindowFile offers the deeper playback read-ahead window, and records
// which of the two open paths a caller took.
type playbackWindowFile struct {
	*memoryUnpackableFile
	playbackOpens int
	scanOpens     int
}

func (f *playbackWindowFile) OpenStreamCtx(ctx context.Context) (io.ReadSeekCloser, error) {
	f.scanOpens++
	return &nopReadSeekCloser{Reader: bytes.NewReader(f.data)}, nil
}

func (f *playbackWindowFile) OpenPlaybackStreamCtx(ctx context.Context) (io.ReadSeekCloser, error) {
	f.playbackOpens++
	return &nopReadSeekCloser{Reader: bytes.NewReader(f.data)}, nil
}

func newPlaybackWindowFile() *playbackWindowFile {
	return &playbackWindowFile{memoryUnpackableFile: &memoryUnpackableFile{name: "movie.mkv", data: []byte("payload")}}
}

// Direct playback is the common case and must get the playback-sized read-ahead
// window; it used to open through OpenStreamCtx, the window sized for RAR scans
// and PAR2 repair, and so ran three times shallower than archive playback did.
func TestDirectBlueprintOpensWithPlaybackWindow(t *testing.T) {
	f := newPlaybackWindowFile()
	b := &DirectBlueprint{FileName: "movie.mkv", FileIndex: 0}

	stream, _, _, err := b.Open(context.Background(), []UnpackableFile{f}, "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer stream.Close()

	if f.playbackOpens != 1 {
		t.Errorf("playback opens = %d, want 1", f.playbackOpens)
	}
	if f.scanOpens != 0 {
		t.Errorf("scan opens = %d, want 0 (direct playback must not use the scan window)", f.scanOpens)
	}
}

// A file that offers no playback window still has to open.
func TestDirectBlueprintFallsBackWhenNoPlaybackWindow(t *testing.T) {
	f := &memoryUnpackableFile{name: "movie.mkv", data: []byte("payload")}
	b := &DirectBlueprint{FileName: "movie.mkv", FileIndex: 0}

	stream, _, _, err := b.Open(context.Background(), []UnpackableFile{f}, "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer stream.Close()
}

// renamedFile embeds the UnpackableFile interface, so capabilities the wrapped
// file offers beyond that interface are not promoted through the wrapper. A
// deobfuscated release must not silently drop back to the shallow window.
func TestRenamedFileForwardsPlaybackWindow(t *testing.T) {
	inner := newPlaybackWindowFile()
	wrapped := &renamedFile{UnpackableFile: inner, name: "Movie.2010.mkv"}

	stream, err := openPlaybackStream(wrapped, context.Background())
	if err != nil {
		t.Fatalf("openPlaybackStream: %v", err)
	}
	defer stream.Close()

	if inner.playbackOpens != 1 {
		t.Errorf("playback opens = %d, want 1 (capability lost through the rename wrapper)", inner.playbackOpens)
	}
}

// statVolumeFile is a release volume that can STAT its own articles, the way
// a loader.File can.
type statVolumeFile struct {
	*memoryUnpackableFile
	segments int
	missing  map[int]bool
	idless   map[int]bool
	rebuilt  bool
}

func (f *statVolumeFile) SegmentCount() int { return f.segments }
func (f *statVolumeFile) StatSegmentAt(_ context.Context, i int) (bool, error) {
	return !f.missing[i], nil
}
func (f *statVolumeFile) SegmentHasMessageID(i int) bool { return !f.idless[i] }
func (f *statVolumeFile) StatConcurrency() int           { return 7 }
func (f *statVolumeFile) FetchConcurrency() int          { return 9 }
func (f *statVolumeFile) Reconstructed() bool            { return f.rebuilt }

// The article census finds a volume's articles by type assertion. A
// deobfuscated release reached it through renamedFile, which forwarded none
// of those methods, so every obfuscated release was refused by a download
// client ingest as one whose articles "cannot be enumerated".
func TestRenamedFileForwardsArticleCensusCapabilities(t *testing.T) {
	inner := &statVolumeFile{
		memoryUnpackableFile: &memoryUnpackableFile{name: "3f9a0c.bin", data: []byte("x")},
		segments:             12,
		missing:              map[int]bool{4: true},
		idless:               map[int]bool{5: true},
		rebuilt:              true,
	}
	var wrapped UnpackableFile = &renamedFile{UnpackableFile: inner, name: "Show.S01E01.7z.001"}

	stat, ok := wrapped.(interface {
		SegmentCount() int
		StatSegmentAt(context.Context, int) (bool, error)
	})
	if !ok {
		t.Fatal("renamedFile must offer SegmentCount/StatSegmentAt, or the census cannot read a deobfuscated release")
	}
	if got := stat.SegmentCount(); got != 12 {
		t.Errorf("SegmentCount = %d, want 12", got)
	}
	if found, err := stat.StatSegmentAt(context.Background(), 4); err != nil || found {
		t.Errorf("StatSegmentAt(4) = %v, %v; want the inner file's miss", found, err)
	}
	if found, err := stat.StatSegmentAt(context.Background(), 3); err != nil || !found {
		t.Errorf("StatSegmentAt(3) = %v, %v; want found", found, err)
	}
	ids := wrapped.(interface{ SegmentHasMessageID(int) bool })
	if ids.SegmentHasMessageID(5) || !ids.SegmentHasMessageID(6) {
		t.Error("SegmentHasMessageID must report the inner file's NZB-declared holes")
	}
	if n := wrapped.(interface{ StatConcurrency() int }).StatConcurrency(); n != 7 {
		t.Errorf("StatConcurrency = %d, want 7", n)
	}
	if n := wrapped.(interface{ FetchConcurrency() int }).FetchConcurrency(); n != 9 {
		t.Errorf("FetchConcurrency = %d, want 9", n)
	}
	if !wrapped.(interface{ Reconstructed() bool }).Reconstructed() {
		t.Error("Reconstructed must report the inner file's PAR2 rebuild")
	}
}

// A wrapped file that cannot STAT must not read as a verified one.
func TestRenamedFileWithoutStatCapabilityRefusesToStat(t *testing.T) {
	wrapped := &renamedFile{UnpackableFile: &memoryUnpackableFile{name: "a", data: []byte("x")}, name: "b.mkv"}
	if found, err := wrapped.StatSegmentAt(context.Background(), 0); err == nil || found {
		t.Errorf("StatSegmentAt = %v, %v; want an error", found, err)
	}
	if wrapped.SegmentCount() != 0 {
		t.Error("SegmentCount must be 0 when the inner file has no articles to count")
	}
}
