package unpack

import (
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"sync/atomic"
	"testing"
	"unicode/utf16"
)

// sevenNum is the 7z variable-length NUMBER (up to 2^28).
func sevenNum(v uint64) []byte {
	switch {
	case v < 0x80:
		return []byte{byte(v)}
	case v < 0x4000:
		return []byte{0x80 | byte(v>>8), byte(v)}
	case v < 0x200000:
		return []byte{0xC0 | byte(v>>16), byte(v), byte(v >> 8)}
	}
	return []byte{0xE0 | byte(v>>24), byte(v), byte(v >> 8), byte(v >> 16)}
}

// movieAndRarSevenZip is a two-folder 7z: the first folder holds the movie under an
// LZMA coder (never decoded here: only the header is read), the second stores an
// inner RAR.
func movieAndRarSevenZip(movieName string, movie []byte, rarName string, rar []byte) []byte {
	h := []byte{0x01, 0x04, 0x06, 0x00, 0x02, 0x09}
	h = append(h, sevenNum(uint64(len(movie)))...)
	h = append(h, sevenNum(uint64(len(rar)))...)
	h = append(h, 0x00, 0x07, 0x0B, 0x02, 0x00)
	h = append(h, 0x01, 0x23, 0x03, 0x01, 0x01, 0x01, 0x00) // LZMA, one property byte
	h = append(h, 0x01, 0x01, 0x00)                         // Copy
	h = append(h, 0x0C)
	h = append(h, sevenNum(uint64(len(movie)))...)
	h = append(h, sevenNum(uint64(len(rar)))...)
	h = append(h, 0x00, 0x08, 0x0D, 0x01, 0x01, 0x00, 0x00, 0x05, 0x02)
	names := []byte{0}
	for _, n := range []string{movieName, rarName} {
		for _, u := range utf16.Encode([]rune(n + "\x00")) {
			names = binary.LittleEndian.AppendUint16(names, u)
		}
	}
	h = append(h, 0x11)
	h = append(h, sevenNum(uint64(len(names)))...)
	h = append(h, names...)
	h = append(h, 0x00, 0x00)

	packed := append(append([]byte(nil), movie...), rar...)
	start := binary.LittleEndian.AppendUint64(nil, uint64(len(packed)))
	start = binary.LittleEndian.AppendUint64(start, uint64(len(h)))
	start = binary.LittleEndian.AppendUint32(start, crc32.ChecksumIEEE(h))
	out := []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C, 0, 4}
	out = binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(start))
	out = append(out, start...)
	out = append(out, packed...)
	return append(out, h...)
}

// A volume that sizes normally for the first (direct) look and cannot be read for
// the second (the nested scan's reopen).
type unreadableOnReopen struct {
	*memoryUnpackableFile
	sized atomic.Int32
}

func (f *unreadableOnReopen) EnsureSegmentMap() error { f.sized.Add(1); return nil }
func (f *unreadableOnReopen) ReadAt(p []byte, off int64) (int, error) {
	if f.sized.Load() >= 2 {
		return 0, errInconclusiveRead
	}
	return f.memoryUnpackableFile.ReadAt(p, off)
}

// The outer 7z's movie is compressed, which is a verdict on that movie alone; the
// stored inner RAR beside it plays. When the nested scan that would have looked in
// it cannot read, the result is the unreadable nested scan, not the compression
// verdict, and nothing is cached.
func TestNestedSevenZipReadFailureIsNotReplacedByTheOuterCompressionVerdict(t *testing.T) {
	target := EpisodeTarget{Season: 1, Episode: 1}
	inner := storedRar5(nil, "Show.S01E01.mkv", mkvBytes(8<<10))
	archive := movieAndRarSevenZip("Show.S01E01.mkv", mkvBytes(8<<10), "extras.rar", inner)
	sz := &unreadableOnReopen{memoryUnpackableFile: &memoryUnpackableFile{name: "release.7z", data: archive}}

	_, _, _, bp, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{sz}, nil, "", target)
	if err == nil {
		t.Fatal("expected a failure")
	}
	if !IsUnsettledRetrieval(err) {
		t.Fatalf("the nested scan's failure to read was dropped for the outer verdict: %v", err)
	}
	if bp != nil {
		t.Fatalf("a failed plan was cached over an unread nested archive: %T", bp)
	}

	// Control: with the volume readable the stored inner RAR plays.
	ok := &memoryUnpackableFile{name: "release.7z", data: archive}
	s, _, _, _, err := GetMediaStreamForEpisode(context.Background(), []UnpackableFile{ok}, nil, "", target)
	if err != nil {
		t.Fatalf("control: the readable release must play: %v", err)
	}
	_ = s.Close()
}

// bigOpaque is a large file with no media or archive name whose stream opens and
// reads as non-media, but whose positioned reads (what an archive scan uses) fail.
type bigOpaque struct {
	*memoryUnpackableFile
	scanErr error
}

func (f *bigOpaque) Size() int64             { return 60 << 20 }
func (f *bigOpaque) EnsureSegmentMap() error { return nil }
func (f *bigOpaque) ReadAt(p []byte, off int64) (int, error) {
	if f.scanErr != nil {
		return 0, f.scanErr
	}
	return f.memoryUnpackableFile.ReadAt(p, off)
}
func (f *bigOpaque) OpenReaderAt(ctx context.Context, off int64) (io.ReadCloser, error) {
	if f.scanErr != nil {
		return nil, f.scanErr
	}
	return f.memoryUnpackableFile.OpenReaderAt(ctx, off)
}

// The heuristic scan of an unnamed large file is the last archive look before the
// direct-file fallbacks. When it cannot read, a refusal of the largest-file fallback
// is a finding about bytes nobody saw.
func TestHeuristicScanReadFailureIsNotCachedAsARefusal(t *testing.T) {
	target := EpisodeTarget{Season: 1, Episode: 1}
	f := &bigOpaque{memoryUnpackableFile: &memoryUnpackableFile{name: "Release.data", data: make([]byte, 4096)}, scanErr: errInconclusiveRead}
	_, _, _, bp, err := GetMediaStreamForEpisodeWithHints(context.Background(), []UnpackableFile{f}, nil, "", target, StreamSelectionHints{})
	t.Logf("err=%v bp=%T", err, bp)
	if err == nil || !IsUnsettledRetrieval(err) || bp != nil {
		t.Fatalf("an unread heuristic scan was settled: err=%v bp=%T", err, bp)
	}

	f.scanErr = nil
	_, _, _, bp, err = GetMediaStreamForEpisodeWithHints(context.Background(), []UnpackableFile{f}, nil, "", target, StreamSelectionHints{})
	if err == nil || IsUnsettledRetrieval(err) || bp == nil {
		t.Fatalf("control: the same release read in full is a settled refusal: err=%v bp=%T", err, bp)
	}
}
