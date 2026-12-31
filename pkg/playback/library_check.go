package playback

import (
	"context"
	"errors"

	"streamnzb/pkg/session"
	"streamnzb/pkg/usenet/pool"
)

// VerifyLibraryNZB asks the providers whether a stored release's articles are
// still there: a sample over its volumes, as a play's pre-flight takes, or with
// everyArticle all of them. false with a nil error means articles are missing
// on every provider; an error means no verdict was reached, and the caller
// leaves the release as it is.
func (p *Service) VerifyLibraryNZB(ctx context.Context, nzb []byte, meta *session.AvailReportMeta, everyArticle bool) (bool, error) {
	if p == nil || p.Sessions == nil {
		return false, errors.New("playback is not available")
	}
	files, err := p.Sessions.LibraryNZBFiles(ctx, nzb, meta)
	if err != nil {
		return false, err
	}
	// A remembered miss would confirm itself.
	ctx = pool.WithFreshStat(ctx)
	if everyArticle {
		vols := make([]statCapableFile, len(files))
		for i, f := range files {
			vols[i] = f
		}
		return libraryVerdict(true, verifyEveryArticle(ctx, vols, nil))
	}
	return libraryVerdict(VerifyRequiredArchivesExist(ctx, files))
}

// libraryVerdict turns the pre-flight's answer, where a proven miss is an
// error, into the sweep's, where an error means it could not tell.
func libraryVerdict(exists bool, err error) (bool, error) {
	if errors.Is(err, ErrFirstSegmentUnavailable) {
		return false, nil
	}
	return exists && err == nil, err
}
