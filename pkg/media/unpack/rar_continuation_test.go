package unpack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

const splitMediaName = "movie.mkv"

// rar5SplitVolume is volume index of a stored RAR5 set carrying one slice of a
// file that spans the whole set.
func rar5SplitVolume(index, volumes int, total int64, data []byte) []byte {
	out := append([]byte("Rar!\x1A\x07"), 0x01, 0x00)
	if index == 0 {
		out = append(out, rarBlock(1, 0, 0, rarVint(0x01))...)
	} else {
		out = append(out, rarBlock(1, 0, 0, append(rarVint(0x03), rarVint(uint64(index))...))...)
	}
	body := rarVint(0)
	body = append(body, rarVint(uint64(total))...)
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(0)...) // method 0: stored
	body = append(body, rarVint(0)...)
	body = append(body, rarVint(uint64(len(splitMediaName)))...)
	body = append(body, splitMediaName...)
	flags, end := uint64(0x0002), uint64(0)
	if index > 0 {
		flags |= 0x0008 // continues from the previous volume
	}
	if index < volumes-1 {
		flags |= 0x0010 // continues in the next volume
		end = 0x0001    // archive end: not the last volume
	}
	out = append(out, rarBlock(2, flags, int64(len(data)), body)...)
	out = append(out, data...)
	return append(out, rarBlock(5, 0, 0, rarVint(end))...)
}

// refusingVolume fails its first `failures` reads, the way a volume does while
// its segment map is being disproved and rebuilt.
type refusingVolume struct {
	*memoryUnpackableFile
	failures int
	err      error
	refused  int
}

func (f *refusingVolume) refuse() error {
	if f.refused < f.failures {
		f.refused++
		return f.err
	}
	return nil
}

func (f *refusingVolume) OpenReaderAt(ctx context.Context, off int64) (io.ReadCloser, error) {
	if err := f.refuse(); err != nil {
		return nil, err
	}
	return f.memoryUnpackableFile.OpenReaderAt(ctx, off)
}

func (f *refusingVolume) ReadAt(p []byte, off int64) (int, error) {
	if err := f.refuse(); err != nil {
		return 0, err
	}
	return f.memoryUnpackableFile.ReadAt(p, off)
}

// splitSet is a three-volume set whose second volume refuses its first reads.
func splitSet(failures int, err error) (payload []byte, second *refusingVolume, files []UnpackableFile) {
	const slice = 4096
	payload = make([]byte, 3*slice)
	for i := range payload {
		payload[i] = byte(i*7 + i/slice)
	}
	volume := func(i int) *memoryUnpackableFile {
		return &memoryUnpackableFile{
			name: []string{"release.part1.rar", "release.part2.rar", "release.part3.rar"}[i],
			data: rar5SplitVolume(i, 3, int64(len(payload)), payload[i*slice:(i+1)*slice]),
		}
	}
	second = &refusingVolume{memoryUnpackableFile: volume(1), failures: failures, err: err}
	return payload, second, []UnpackableFile{volume(0), second, volume(2)}
}

// A second volume whose first reads are refused is asked again, and the plan
// that comes out serves the file's own bytes past the first volume.
func TestContinuationProbeRetriesARefusedRead(t *testing.T) {
	for _, failures := range []int{0, 1, continuationProbeAttempts - 1} {
		payload, _, files := splitSet(failures, errors.New("refusing to serve shifted bytes"))
		ctx, _ := withInterruptRecorder(context.Background())
		bp, err := ScanArchive(ctx, files, "", EpisodeTarget{})
		if err != nil {
			t.Fatalf("%d refused reads: ScanArchive: %v", failures, err)
		}
		stream, _, _, err := StreamFromBlueprint(ctx, bp, "")
		if err != nil {
			t.Fatalf("StreamFromBlueprint: %v", err)
		}
		got, err := io.ReadAll(stream)
		_ = stream.Close()
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("%d refused reads: stream differs from the stored file (%d of %d bytes, err %v)", failures, len(got), len(payload), err)
		}
	}
}

// A deadline that a later attempt recovered from left nothing open.
func TestContinuationProbeSettlesARecoveredInterruption(t *testing.T) {
	_, _, files := splitSet(1, context.DeadlineExceeded)
	ctx, _ := withInterruptRecorder(context.Background())
	if _, err := ScanArchive(ctx, files, "", EpisodeTarget{}); err != nil {
		t.Fatalf("ScanArchive: %v", err)
	}
	if unresolvedInterrupt(ctx) {
		t.Fatal("a recovered read left the scan's outcome open")
	}
}

// Without the second volume's layout there is no plan: guessing offset zero
// serves RAR headers as video for everything after the first volume.
func TestUnreadableContinuationFailsTheScan(t *testing.T) {
	t.Run("read keeps failing", func(t *testing.T) {
		refused := errors.New("refusing to serve shifted bytes")
		_, second, files := splitSet(1<<30, refused)
		bp, err := ScanArchive(context.Background(), files, "", EpisodeTarget{})
		if !errors.Is(err, refused) {
			t.Fatalf("got plan %+v, err %v; want the read failure", bp, err)
		}
		if second.refused != continuationProbeAttempts {
			t.Fatalf("second volume was asked %d times, want %d", second.refused, continuationProbeAttempts)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		_, _, files := splitSet(1<<30, context.DeadlineExceeded)
		ctx, _ := withInterruptRecorder(context.Background())
		if _, err := ScanArchive(ctx, files, "", EpisodeTarget{}); err == nil {
			t.Fatal("expected the scan to fail")
		}
		if !unresolvedInterrupt(ctx) {
			t.Fatal("the interruption behind the failure was lost")
		}
	})
	// The lister tolerates a damaged header in a sibling volume and reports only
	// what it saw before it, so this arrives as a short answer, not an error.
	t.Run("damaged header", func(t *testing.T) {
		_, second, files := splitSet(0, nil)
		for i := 20; i < 40; i++ {
			second.data[i] ^= 0xff
		}
		bp, err := ScanArchive(context.Background(), files, "", EpisodeTarget{})
		if !errors.Is(err, ErrArchiveListingIncomplete) || errors.Is(err, ErrArchiveVolumesMissing) {
			t.Fatalf("got plan %+v, err %v; want a failure without a verdict", bp, err)
		}
	})
}
