# RAR corpus check

Before changing anything in `pkg/media/rar`, `pkg/media/unpack` or the scanner that reads archives, record what the current reader says about real archives, then diff the result after the change.

Unit tests over hand-built archive structures won't catch the bad case. A reader bug doesn't crash anything: a wrong part offset just streams the wrong bytes, which looks exactly like a damaged post.

```bash
# once, before the change — writes <corpus>/rar-golden.json
STREAMNZB_RAR_CORPUS=/path/to/archives go test ./pkg/media/unpack/ -run TestRARCorpus
# after the change — any difference is a regression to explain
STREAMNZB_RAR_CORPUS=/path/to/archives go test ./pkg/media/unpack/ -run TestRARCorpus
```

- The corpus is whatever archives you have. The golden file lives next to them rather than in the repo, because it names your files.
- `STREAMNZB_RAR_CORPUS_PASSWORD` covers encrypted sets.
- `STREAMNZB_RAR_CORPUS_UPDATE=1` re-records the golden file deliberately.
- The test skips when the variable is unset, so CI is unaffected.
- If no corpus is available, say so in the PR rather than skipping the check silently.

`pkg/media/rar` reads headers, volumes and stored (uncompressed) data only. It must never learn to decompress.
