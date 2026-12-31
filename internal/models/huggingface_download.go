package models

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrAccess means Hugging Face refuses the files, which trying again does not
// change.
var ErrAccess = errors.New("Hugging Face does not give access to the model")

// Exec runs a command in the engine's container.
type Exec func(ctx context.Context, command []string, stdin io.Reader, stdout io.Writer) error

// Variables only so tests can shorten them.
var (
	hubChunk        = int64(256) << 20
	hubStallTimeout = 3 * time.Minute
	hubRetryPause   = 2 * time.Second
	hubShortCommand = time.Minute
	hubHashTimeout  = 30 * time.Minute
)

const hubAttempts = 5 // in a row without one new byte

var hubSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The commands run in the engine's container with only checksums and offsets as
// arguments. The engine finds a file by its checksum in its own blob folder;
// ".done" marks the files put there, so an older version can be removed.
const (
	hubStateScript = `set -eu
part=/models/huggingface/$1.partial; blob=/models/store/blobs/sha256-$1
if [ -f "$blob" ]; then echo "done $(stat -c %s "$blob")"; elif [ -f "$part" ]; then echo "partial $(stat -c %s "$part")"; else echo "none 0"; fi`
	hubCleanScript = `set -eu
mkdir -p /models/huggingface /models/store/blobs
for path in /models/huggingface/*.partial /models/huggingface/*.done; do
  [ -f "$path" ] || continue
  name=${path##*/}; sum=${name%.*}
  case " $* " in *" $sum "*) continue;; esac
  case "$path" in *.done) rm -f "/models/store/blobs/sha256-$sum";; esac
  rm -f "$path"
done`
	hubWriteScript = `exec dd of="/models/huggingface/$1.partial" bs=1M iflag=fullblock oflag=seek_bytes seek="$2" conv=notrunc,fdatasync status=none`
	hubHashScript  = `exec sha256sum < "/models/huggingface/$1.partial"`
	hubDropScript  = `exec rm -f "/models/huggingface/$1.partial"`
	hubKeepScript  = `set -eu
: > "/models/huggingface/$1.done"
mv "/models/huggingface/$1.partial" "/models/store/blobs/sha256-$1"`
)

// hubModelName is what the engine calls the imported files. The digest is in the
// name, so another version is never mistaken for the approved one.
func hubModelName(s Selection) string { return "hakopod-hf:" + s.Digest }

// engineReference is the name the engine lists the downloaded weights under.
func (s Selection) engineReference() string {
	if s.HuggingFace != nil {
		return hubModelName(s)
	}
	return s.Reference
}

// Download brings the approved files into the engine's volume and imports them.
//
// Hakopod reads them from Hugging Face itself and writes them through a command
// in the engine's container. The engine therefore needs no internet access, and
// a token never leaves the control plane. Finished parts stay on the volume, so
// a restart of either side continues where it stopped.
func (h *Hub) Download(ctx context.Context, exec Exec, dial Dial, s Selection, token string, progress func(Progress)) error {
	if s.HuggingFace == nil || !hubSHA.MatchString(s.Digest) {
		return failure(ErrDownload, "the saved model has no Hugging Face files")
	}
	source := *s.HuggingFace
	if source.Digest() != s.Digest {
		return failure(ErrUpstreamDigest, "the saved files do not match the approved digest")
	}
	engine, err := newOllamaClient(dial)
	if err != nil {
		return err
	}
	defer engine.http.CloseIdleConnections()
	if _, present, err := engine.tag(ctx, hubModelName(s)); err != nil || present {
		return err
	}
	var last Progress
	report := func(completed int64) {
		p := Progress{CompletedBytes: completed, TotalBytes: source.bytes()}
		if p != last && progress != nil {
			progress(p)
		}
		last = p
	}
	sums := []string{}
	for _, f := range source.Files {
		if !hubSHA.MatchString(f.SHA256) || f.Bytes < 1 || !validHubPath(f.Path) {
			return failure(ErrDownload, "the saved file list is invalid")
		}
		sums = append(sums, f.SHA256)
	}
	d := &hubDownload{hub: h, exec: exec, source: source, token: token}
	if _, err := d.run(ctx, hubShortCommand, hubCleanScript, nil, sums...); err != nil {
		return err
	}
	finished := int64(0)
	for _, f := range source.Files {
		if err := d.file(ctx, f, func(n int64) { report(finished + n) }); err != nil {
			return err
		}
		finished += f.Bytes
		report(finished)
	}
	return engine.importFiles(ctx, hubModelName(s), sums)
}

type hubDownload struct {
	hub    *Hub
	exec   Exec
	source HuggingFace
	token  string
}

func (d *hubDownload) run(ctx context.Context, limit time.Duration, script string, stdin io.Reader, args ...string) (string, error) {
	call, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var out bytes.Buffer
	err := d.exec(call, append([]string{"sh", "-c", script, "hakopod"}, args...), stdin, &limitedBuffer{&out, 4096})
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", volumeFailure(err)
	}
	return strings.TrimSpace(out.String()), nil
}

func volumeFailure(err error) error {
	if diskFullText.MatchString(err.Error()) {
		return failure(ErrDiskFull, err.Error())
	}
	return failure(ErrEngineUnreachable, "writing to its volume: "+err.Error())
}

type limitedBuffer struct {
	out  *bytes.Buffer
	left int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.left)
	b.out.Write(p[:keep])
	b.left -= keep
	return len(p), nil
}

func (d *hubDownload) state(ctx context.Context, f HubFile) (done bool, size int64, err error) {
	out, err := d.run(ctx, hubShortCommand, hubStateScript, nil, f.SHA256)
	if err != nil {
		return false, 0, err
	}
	word, number, _ := strings.Cut(out, " ")
	size, parsed := strconv.ParseInt(number, 10, 64)
	if parsed != nil || size < 0 || word != "done" && word != "partial" && word != "none" {
		return false, 0, failure(ErrEngineUnreachable, "its volume gave an unexpected answer")
	}
	return word == "done", size, nil
}

func (d *hubDownload) file(ctx context.Context, f HubFile, report func(int64)) error {
	done, size, err := d.state(ctx, f)
	if err != nil {
		return err
	}
	if done {
		if size != f.Bytes {
			return failure(ErrDownload, "a file on the volume does not have its expected size")
		}
		return nil
	}
	if size > f.Bytes {
		if _, err := d.run(ctx, hubShortCommand, hubDropScript, nil, f.SHA256); err != nil {
			return err
		}
		size = 0
	}
	report(size)
	for failures := 0; size < f.Bytes; {
		err := d.chunk(ctx, f, size, report)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			size, failures = min(size+hubChunk, f.Bytes), 0
			continue
		}
		if errors.Is(err, ErrDiskFull) || errors.Is(err, ErrAccess) || errors.Is(err, ErrUpstreamDigest) {
			return err
		}
		// Count from what the volume really has.
		_, kept, stateErr := d.state(ctx, f)
		if stateErr != nil {
			return stateErr
		}
		if kept > f.Bytes {
			return failure(ErrDownload, "a file on the volume is larger than expected")
		}
		if failures++; kept > size {
			failures = 0
		}
		if size = kept; failures >= hubAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(hubRetryPause << failures):
		}
	}
	sum, err := d.run(ctx, hubHashTimeout, hubHashScript, nil, f.SHA256)
	if err != nil {
		return err
	}
	if sum, _, _ = strings.Cut(sum, " "); sum != f.SHA256 {
		if _, err := d.run(ctx, hubShortCommand, hubDropScript, nil, f.SHA256); err != nil {
			return err
		}
		return failure(ErrDownload, "the downloaded file does not match its checksum, so it was removed")
	}
	_, err = d.run(ctx, hubShortCommand, hubKeepScript, nil, f.SHA256)
	return err
}

// chunk copies one bounded part. A broken connection leaves what arrived on the
// volume.
func (d *hubDownload) chunk(ctx context.Context, f HubFile, offset int64, report func(int64)) error {
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	watchdog := time.AfterFunc(hubStallTimeout, cancel)
	defer watchdog.Stop()
	var body io.ReadCloser
	_, err := d.hub.as(d.token, func(token string) (err error) {
		body, err = d.hub.open(call, d.source.Repository, d.source.Commit, f, token, offset, min(hubChunk, f.Bytes-offset))
		return err
	})
	if err != nil {
		if call.Err() != nil && ctx.Err() == nil {
			return failure(ErrDownload, "Hugging Face sent nothing for "+hubStallTimeout.String())
		}
		return downloadError(err)
	}
	defer body.Close()
	want := min(hubChunk, f.Bytes-offset)
	in := &hubBody{in: body, moved: func(n int64) {
		watchdog.Reset(hubStallTimeout)
		report(offset + n)
	}}
	err = d.exec(call, []string{"sh", "-c", hubWriteScript, "hakopod", f.SHA256, strconv.FormatInt(offset, 10)}, in, io.Discard)
	read, broken := in.result()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case call.Err() != nil:
		return failure(ErrDownload, "no progress for "+hubStallTimeout.String())
	case err != nil && diskFullText.MatchString(err.Error()):
		return failure(ErrDiskFull, err.Error())
	case broken != nil:
		return failure(ErrDownload, "the connection to Hugging Face broke: "+withoutURL(broken).Error())
	case err != nil:
		return volumeFailure(err)
	case read != want:
		return failure(ErrDownload, fmt.Sprintf("Hugging Face sent %d of %d bytes", read, want))
	}
	return nil
}

// downloadError maps what the Hub answered to the failures the reconciler knows.
func downloadError(err error) error {
	switch hubCode(err) {
	case HubNotFound, HubTokenRequired, HubTermsRequired, HubTokenRefused:
		return failure(ErrAccess, err.Error())
	}
	return failure(ErrDownload, err.Error())
}

// CheckUpstream finds where the approved files can be read now. It returns an
// UpstreamChange when Hugging Face has different ones.
func (h *Hub) CheckUpstream(ctx context.Context, s Selection, token string) (HuggingFace, error) {
	if s.HuggingFace == nil {
		return HuggingFace{}, failure(ErrDownload, "the saved model has no Hugging Face files")
	}
	now, _, err := h.Locate(ctx, *s.HuggingFace, s.Quant, token)
	if hubCode(err) != "" {
		return now, downloadError(err)
	}
	return now, err
}

type importRequest struct {
	Model  string            `json:"model"`
	Files  map[string]string `json:"files"`
	Stream *bool             `json:"stream"`
}

// importFiles makes a model of files that are already in the engine's blob
// folder. The names are ours; the publisher's never reach the engine.
func (c ollamaClient) importFiles(ctx context.Context, name string, sums []string) error {
	request := importRequest{Model: name, Files: map[string]string{}, Stream: new(bool)}
	for i, sum := range sums {
		if raw, err := hex.DecodeString(sum); err != nil || len(raw) != 32 {
			return failure(ErrDownload, "the saved file list is invalid")
		}
		file := "model.gguf"
		if len(sums) > 1 {
			file = fmt.Sprintf("model-%05d-of-%05d.gguf", i+1, len(sums))
		}
		request.Files[file] = "sha256:" + sum
	}
	var created struct {
		Status string `json:"status"`
	}
	if err := c.load(ctx, "/api/create", request, &created); err != nil {
		return err
	}
	if created.Status != "success" {
		return failure(ErrLoad, "the engine did not import the downloaded files")
	}
	return nil
}

// hubBody counts what the volume took and keeps a read error, because the
// command only sees the end of its input.
type hubBody struct {
	in    io.Reader
	moved func(int64)

	mu   sync.Mutex
	read int64
	err  error
}

func (b *hubBody) Read(p []byte) (int, error) {
	n, err := b.in.Read(p)
	b.mu.Lock()
	b.read += int64(n)
	total := b.read
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	b.mu.Unlock()
	if n > 0 {
		b.moved(total)
	}
	return n, err
}

func (b *hubBody) result() (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read, b.err
}
