package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// HuggingFacePrefix starts the catalog id of a model from Hugging Face. A
// catalog id has no slash, so the two cannot be confused.
const HuggingFacePrefix = "hf.co/"

// HuggingFace is where a model's files come from, exactly as they were
// approved, with the facts its GGUF header states. It is saved with the model,
// so changing or retrying it needs no new look at the Hub.
type HuggingFace struct {
	Repository string    `json:"repository"` // owner/name
	Revision   string    `json:"revision"`   // the branch or tag it was chosen from
	Commit     string    `json:"commit"`
	Files      []HubFile `json:"files"`

	Architecture  string `json:"architecture"`
	Kind          string `json:"kind"`
	Parameters    int64  `json:"parameters"`
	ContextLength int64  `json:"context_length"`
	BytesPerToken int64  `json:"bytes_per_token"`
	ActivePercent int64  `json:"active_percent,omitempty"`
	ChatTemplate  bool   `json:"chat_template"`

	License   string `json:"license"`         // as the publisher states it; empty when they do not
	Gated     string `json:"gated,omitempty"` // auto or manual: the publisher's terms must be accepted
	Private   bool   `json:"private,omitempty"`
	TokenUsed bool   `json:"token_used,omitempty"` // reading it needed the saved token
}

type HubFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// HubVersion is one quantization in a repository, in one file or in parts.
type HubVersion struct {
	Name  string    `json:"name"`
	Bytes int64     `json:"bytes"`
	Files []HubFile `json:"files"`
	label string    // the quantization in the file name
}

// HubModel is one repository at one commit.
type HubModel struct {
	Repository string
	Revision   string
	Commit     string
	License    string
	Gated      string
	Private    bool
	TokenUsed  bool
	Downloads  int64
	BaseModels []string
	Versions   []HubVersion // smallest first
	Unlisted   int          // GGUF files that cannot be offered
	Weights    bool         // it has model files in another format
}

// HubConversion is another repository that holds GGUF files of a model.
type HubConversion struct {
	Repository string `json:"repository"`
	Publisher  string `json:"publisher"`
	Downloads  int64  `json:"downloads"`
	Gated      bool   `json:"gated"`
}

type HubErrorCode string

const (
	HubInvalid       HubErrorCode = "hugging_face_invalid"
	HubNotFound      HubErrorCode = "hugging_face_not_found"
	HubTokenRequired HubErrorCode = "hugging_face_token_required"
	HubTermsRequired HubErrorCode = "hugging_face_terms_required"
	HubTokenRefused  HubErrorCode = "hugging_face_token_refused"
	HubRateLimited   HubErrorCode = "hugging_face_rate_limited"
	HubUnreachable   HubErrorCode = "hugging_face_unreachable"
	HubNoGGUF        HubErrorCode = "hugging_face_no_gguf"
	HubUnsupported   HubErrorCode = "hugging_face_unsupported"
)

// HubError is a problem a user can act on. Its text never holds a token or a
// signed address.
type HubError struct {
	Code    HubErrorCode
	Message string
}

func (e *HubError) Error() string { return e.Message }

func hubError(code HubErrorCode, format string, values ...any) error {
	return &HubError{code, fmt.Sprintf(format, values...)}
}

func hubCode(err error) HubErrorCode {
	var e *HubError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// HubReference is what a user typed, checked.
type HubReference struct {
	Repository string
	Revision   string // empty for the default branch
	Version    string // after a colon, such as Q4_K_M
	File       string // from a pasted link to one file
}

var (
	hubName     = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9._-]{0,94}[A-Za-z0-9_])?$`)
	hubRevision = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,127}$`)
	hubCommit   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hubVersion  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/+-]{0,199}$`)
	hubLicense  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,79}$`)
	hubToken    = regexp.MustCompile(`^[\x21-\x7e]{8,512}$`)
)

// ValidHubToken only rejects what cannot be a token, so that a pasted line or
// file fails here and not in a request header.
func ValidHubToken(token string) bool { return hubToken.MatchString(token) }

func validHubRepository(repository string) bool {
	owner, name, ok := strings.Cut(repository, "/")
	valid := func(s string) bool {
		return hubName.MatchString(s) && !strings.Contains(s, "..") && !strings.Contains(s, "--")
	}
	return ok && valid(owner) && valid(name)
}

// ValidHubRevision accepts a branch, a tag or a commit.
func ValidHubRevision(revision string) bool {
	return hubRevision.MatchString(revision) && !strings.Contains(revision, "..") && !strings.Contains(revision, "//") && !strings.HasSuffix(revision, "/")
}

// ValidHubCommit accepts a full commit.
func ValidHubCommit(commit string) bool { return hubCommit.MatchString(commit) }

func validHubPath(path string) bool {
	return len(path) <= 255 && hubVersion.MatchString(path) && !slices.ContainsFunc(strings.Split(path, "/"), func(part string) bool {
		return part == "" || part == "." || part == ".."
	})
}

// ParseHubReference accepts owner/name, hf.co/owner/name with an optional
// :version, and a link copied from huggingface.co. It keeps only the names; the
// address Hakopod contacts never comes from the user.
func ParseHubReference(text string) (HubReference, error) {
	text = strings.TrimSpace(text)
	invalid := hubError(HubInvalid, "Enter a Hugging Face model as owner/name, or paste its huggingface.co address.")
	if len(text) > 600 {
		return HubReference{}, invalid
	}
	rest, link := text, false
	for _, scheme := range []string{"https://", "http://"} {
		rest = strings.TrimPrefix(rest, scheme)
	}
	secure := rest != text
	rest = strings.TrimPrefix(rest, "www.")
	for _, host := range []string{"huggingface.co/", "hf.co/"} {
		if after, ok := strings.CutPrefix(rest, host); ok {
			rest, link = after, true
			break
		}
	}
	if secure && !link {
		return HubReference{}, hubError(HubInvalid, "Only huggingface.co addresses can be used. Enter the model as owner/name.")
	}
	rest, _, _ = strings.Cut(rest, "#")
	rest, _, _ = strings.Cut(rest, "?")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if link && (parts[0] == "datasets" || parts[0] == "spaces" || parts[0] == "collections") {
		return HubReference{}, hubError(HubInvalid, "This address is not a model. Open the model's own page on huggingface.co and copy that address.")
	}
	if len(parts) < 2 {
		return HubReference{}, invalid
	}
	var ref HubReference
	name, version, colon := strings.Cut(strings.Join(parts[1:], "/"), ":")
	if colon {
		ref.Version = version
		if !hubVersion.MatchString(version) {
			return HubReference{}, invalid
		}
	}
	parts = append(parts[:1], strings.Split(name, "/")...)
	ref.Repository = parts[0] + "/" + parts[1]
	if !validHubRepository(ref.Repository) {
		return HubReference{}, invalid
	}
	if len(parts) == 2 {
		return ref, nil
	}
	if !link || colon || len(parts) < 4 && !(len(parts) == 3 && parts[2] == "tree") || !slices.Contains([]string{"tree", "blob", "resolve"}, parts[2]) {
		return HubReference{}, invalid
	}
	if len(parts) == 3 {
		return ref, nil
	}
	if ref.Revision, _ = url.PathUnescape(parts[3]); !ValidHubRevision(ref.Revision) {
		return HubReference{}, invalid
	}
	if len(parts) > 4 && parts[2] != "tree" {
		if ref.File, _ = url.PathUnescape(strings.Join(parts[4:], "/")); !validHubPath(ref.File) {
			return HubReference{}, invalid
		}
	}
	return ref, nil
}

const (
	hubAddress       = "https://huggingface.co"
	hubBodyLimit     = 8 << 20
	hubErrorLimit    = 64 << 10
	hubRedirects     = 5
	hubFileLimit     = 20000
	hubVersionLimit  = 200
	hubPartLimit     = 32
	hubConversions   = 10
	hubHeaderReaders = 4
	hubHeaderCache   = 4 << 20 // bytes of all headers in memory
)

var (
	hubTimeout       = 30 * time.Second
	hubHeaderTimeout = 2 * time.Minute
)

// Hub reads models from huggingface.co. It contacts only that site and the
// hosts its downloads redirect to, and sends a token only to that site.
type Hub struct {
	address *url.URL
	client  *http.Client
	// follows reports whether a download may be fetched from this address.
	follows func(*url.URL) bool
	readers chan struct{}

	mu      sync.Mutex
	headers map[string]*ggufHeader // by SHA-256 of the file
	order   []string               // oldest first
	cached  int64
}

func NewHub() *Hub {
	address, err := url.Parse(hubAddress)
	if err != nil {
		panic(err)
	}
	return newHub(address, &http.Transport{
		Proxy:       nil,
		DialContext: hubDialer().DialContext, TLSHandshakeTimeout: 10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 90 * time.Second, MaxConnsPerHost: 16,
		MaxResponseHeaderBytes: 64 << 10, ForceAttemptHTTP2: true, DisableCompression: true,
	}, hubFollows)
}

// hubFollows allows Hugging Face's own hosts, where its file storage is.
func hubFollows(u *url.URL) bool {
	host := u.Hostname()
	return u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") &&
		(host == "huggingface.co" || host == "hf.co" || strings.HasSuffix(host, ".huggingface.co") || strings.HasSuffix(host, ".hf.co"))
}

// hubDialer checks the address it is about to connect to, after the name was
// resolved, so DNS cannot send a request into a private network.
func hubDialer() *net.Dialer {
	return &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		if to, err := netip.ParseAddrPort(address); err != nil || !hubPublic(to.Addr()) {
			return errors.New("the name leads to an address that is not public")
		}
		return nil
	}}
}

// hubPublic is the only address rule of this client.
func hubPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate()
}

// NewHubAt reads from another address, for tests. Downloads may continue only at
// the second one.
func NewHubAt(address, downloads *url.URL) *Hub {
	return newHub(address, &http.Transport{Proxy: nil, DisableCompression: true}, func(u *url.URL) bool {
		return u.Scheme == downloads.Scheme && u.Host == downloads.Host
	})
}

func newHub(address *url.URL, transport http.RoundTripper, follows func(*url.URL) bool) *Hub {
	return &Hub{
		address: address, client: &http.Client{CheckRedirect: noRedirect, Transport: transport}, follows: follows,
		readers: make(chan struct{}, hubHeaderReaders), headers: map[string]*ggufHeader{},
	}
}

func (h *Hub) url(path string, query url.Values) *url.URL {
	// Every part of path was checked or escaped, so it always parses.
	u, err := url.Parse(h.address.String() + path)
	if err != nil {
		u = &url.URL{Scheme: "invalid"}
	}
	u.RawQuery = query.Encode()
	return u
}

func resolvePath(repository, revision, file string) string {
	parts := strings.Split(file, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return "/" + repository + "/resolve/" + url.PathEscape(revision) + "/" + strings.Join(parts, "/")
}

func (h *Hub) own(u *url.URL) bool { return u.Scheme == h.address.Scheme && u.Host == h.address.Host }

// send follows redirects itself. The token goes only to huggingface.co: a
// download continues at an address that already carries its own permission. With
// stay it stops at the first redirect that leaves huggingface.co.
func (h *Hub) send(ctx context.Context, method string, u *url.URL, token string, byteRange string, stay bool) (*http.Response, error) {
	for range hubRedirects + 1 {
		request, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, hubError(HubUnreachable, "Hugging Face answered with an address that cannot be used.")
		}
		request.Header.Set("User-Agent", "hakopod")
		if byteRange != "" {
			request.Header.Set("Range", byteRange)
		}
		if token != "" && h.own(u) {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := h.client.Do(request)
		if err != nil {
			if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, ctx.Err()
			}
			return nil, hubUnreachable(withoutURL(err))
		}
		switch response.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		default:
			return response, nil
		}
		next, err := u.Parse(response.Header.Get("Location"))
		if err != nil || response.Header.Get("Location") == "" || next.User != nil {
			response.Body.Close()
			return nil, hubError(HubUnreachable, "Hugging Face answered with an address that cannot be used.")
		}
		if !h.own(next) && stay {
			return response, nil
		}
		response.Body.Close()
		if !h.own(next) && !h.follows(next) {
			return nil, hubError(HubUnreachable, "Hugging Face sent the download to %s, which Hakopod does not contact.", printable(next.Hostname(), 100))
		}
		u = next
	}
	return nil, hubError(HubUnreachable, "Hugging Face redirected too many times.")
}

func hubUnreachable(cause error) error {
	// failure removes addresses and credentials and limits the length.
	text := strings.TrimPrefix(failure(ErrDownload, cause.Error()).Error(), ErrDownload.Error()+": ")
	return hubError(HubUnreachable, "Hugging Face could not be reached: %s. Check that this server can open https://huggingface.co, then try again.", strings.TrimRight(text, ". "))
}

// problem turns an answer other than success into something to act on.
func (h *Hub) problem(ctx context.Context, response *http.Response, repository, token string) error {
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, hubErrorLimit))
	code := response.Header.Get("X-Error-Code")
	switch status := response.StatusCode; {
	case status == http.StatusTooManyRequests:
		return hubError(HubRateLimited, "Hugging Face is limiting requests from this server. Try again in a few minutes.")
	case status == http.StatusNotFound && code == "RevisionNotFound":
		return hubError(HubNotFound, "%s has no such branch, tag or commit. Check the name, or leave it out to use main.", repository)
	case status == http.StatusNotFound && code == "EntryNotFound":
		return hubError(HubNotFound, "%s no longer has this file. Look the model up again and choose another version.", repository)
	case status == http.StatusUnauthorized && token == "" && code != "GatedRepo", status == http.StatusNotFound && token == "":
		return hubError(HubNotFound, "Hugging Face shows no public model named %s. Check the name. If the model is private, a token that can read it is needed.", repository)
	case (status == http.StatusUnauthorized || status == http.StatusForbidden) && token == "":
		return hubError(HubTokenRequired, "%s is gated. Accept its terms on huggingface.co, then save a token of that account here.", repository)
	case status == http.StatusUnauthorized && h.refuses(ctx, token):
		return hubError(HubTokenRefused, "Hugging Face does not accept the saved token. It may be revoked or incomplete. Replace it with a new one.")
	case (status == http.StatusUnauthorized || status == http.StatusForbidden) && code == "GatedRepo":
		return hubError(HubTermsRequired, "The account of the saved token has no access to %s yet. Accept its terms on huggingface.co with that account and wait for approval if the publisher reviews requests. A fine-grained token also needs permission to read gated repositories.", repository)
	case status == http.StatusForbidden:
		return hubError(HubTokenRefused, "The saved token may not read %s. Use a token with read access to it.", repository)
	case status == http.StatusUnauthorized, status == http.StatusNotFound:
		return hubError(HubNotFound, "Hugging Face has no model named %s that the saved token can read. Check the name and the token's access.", repository)
	}
	return hubError(HubUnreachable, "Hugging Face answered with HTTP %d. Try again later.", response.StatusCode)
}

// accepted asks who a token belongs to. The Hub gives the same answer for a
// wrong token as for one without access, and this tells them apart. known is
// false when the Hub gave no clear answer.
func (h *Hub) accepted(ctx context.Context, token string) (accepted, known bool) {
	response, err := h.send(ctx, http.MethodGet, h.url("/api/whoami-v2", nil), token, "", false)
	if err != nil {
		return false, false
	}
	response.Body.Close()
	accepted = response.StatusCode == http.StatusOK
	return accepted, accepted || response.StatusCode == http.StatusUnauthorized
}

func (h *Hub) refuses(ctx context.Context, token string) bool {
	accepted, known := h.accepted(ctx, token)
	return known && !accepted
}

// CheckToken refuses only a token that Hugging Face says is wrong. When it gives
// no answer, confirmed is false and the token can still be saved.
func (h *Hub) CheckToken(ctx context.Context, token string) (confirmed bool, err error) {
	call, cancel := context.WithTimeout(ctx, hubTimeout)
	defer cancel()
	accepted, known := h.accepted(call, token)
	if known && !accepted {
		return false, hubError(HubTokenRefused, "Hugging Face does not accept this token. Copy the whole token, or create a new one with read access.")
	}
	return accepted, nil
}

// as tries without the token first, so reading a public model never uses one.
func (h *Hub) as(token string, do func(token string) error) (used bool, err error) {
	err = do("")
	if code := hubCode(err); token == "" || code != HubNotFound && code != HubTokenRequired {
		return false, err
	}
	return true, do(token)
}

func (h *Hub) get(ctx context.Context, u *url.URL, repository, token string, out any) error {
	call, cancel := context.WithTimeout(ctx, hubTimeout)
	defer cancel()
	response, err := h.send(call, http.MethodGet, u, token, "", false)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return h.problem(call, response, repository, token)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, hubBodyLimit+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return hubUnreachable(err)
	}
	if len(body) > hubBodyLimit {
		return hubError(HubUnsupported, "%s lists more files than Hakopod reads.", repository)
	}
	if json.Unmarshal(body, out) != nil {
		return hubError(HubUnreachable, "Hugging Face returned an answer that Hakopod cannot read.")
	}
	return nil
}

// Model reads what a repository holds at a revision. token may be empty.
func (h *Hub) Model(ctx context.Context, repository, revision, token string) (HubModel, error) {
	if revision == "" {
		revision = "main"
	}
	if !validHubRepository(repository) || !ValidHubRevision(revision) {
		return HubModel{}, hubError(HubInvalid, "Enter a Hugging Face model as owner/name, or paste its huggingface.co address.")
	}
	var out struct {
		ID       string          `json:"id"`
		SHA      string          `json:"sha"`
		Private  bool            `json:"private"`
		Gated    json.RawMessage `json:"gated"`
		Tags     []string        `json:"tags"`
		Card     json.RawMessage `json:"cardData"`
		Siblings []struct {
			Name string `json:"rfilename"`
			Size int64  `json:"size"`
			LFS  *struct {
				SHA256 string `json:"sha256"`
				Size   int64  `json:"size"`
			} `json:"lfs"`
		} `json:"siblings"`
		Downloads int64 `json:"downloads"`
	}
	used, err := h.as(token, func(token string) error {
		return h.get(ctx, h.url("/api/models/"+repository+"/revision/"+url.PathEscape(revision), url.Values{"blobs": {"true"}}), repository, token, &out)
	})
	if err != nil {
		return HubModel{}, err
	}
	// The Hub redirects a renamed repository, and a name in other letter case, to
	// the current one. The plan then shows that one.
	if !validHubRepository(out.ID) || !hubCommit.MatchString(out.SHA) || len(out.Siblings) > hubFileLimit {
		return HubModel{}, hubError(HubUnsupported, "Hugging Face describes %s in a way that Hakopod cannot read.", repository)
	}
	m := HubModel{Repository: out.ID, Revision: revision, Commit: out.SHA, Private: out.Private, TokenUsed: used, Downloads: max(0, out.Downloads)}
	var gated string
	if json.Unmarshal(out.Gated, &gated) == nil && gated != "" {
		m.Gated = "manual"
		if gated == "auto" {
			m.Gated = "auto"
		}
	}
	m.License = hubLicenseOf(out.Tags, out.Card)
	for _, tag := range out.Tags {
		base, ok := strings.CutPrefix(tag, "base_model:")
		if ok && validHubRepository(base) && len(m.BaseModels) < 5 {
			m.BaseModels = append(m.BaseModels, base)
		}
	}
	var files []HubFile
	for _, s := range out.Siblings {
		lower := strings.ToLower(s.Name)
		if strings.HasSuffix(lower, ".safetensors") || strings.HasSuffix(lower, ".bin") || strings.HasSuffix(lower, ".pth") {
			m.Weights = true
		}
		if !strings.HasSuffix(lower, ".gguf") {
			continue
		}
		if s.LFS == nil || !catalogDigest.MatchString(s.LFS.SHA256) || !validHubPath(s.Name) || s.LFS.Size < 1 || s.LFS.Size > ggufMaxFile || s.Size != s.LFS.Size {
			m.Unlisted++
			continue
		}
		files = append(files, HubFile{Path: s.Name, Bytes: s.LFS.Size, SHA256: s.LFS.SHA256})
	}
	versions, unlisted := hubVersions(files)
	m.Versions, m.Unlisted = versions, m.Unlisted+unlisted
	return m, nil
}

func hubLicenseOf(tags []string, card json.RawMessage) string {
	license := ""
	for _, tag := range tags {
		if value, ok := strings.CutPrefix(tag, "license:"); ok && hubLicense.MatchString(value) {
			license = value
			break
		}
	}
	if license == "" || license == "other" {
		var named struct {
			Name string `json:"license_name"`
		}
		if json.Unmarshal(card, &named) == nil && printable(named.Name, 80) != "" {
			return printable(named.Name, 80)
		}
	}
	return license
}

var (
	hubPart  = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)
	hubLabel = regexp.MustCompile(`(?i)(?:^|[-._/])((?:UD-)?(?:IQ\d|Q\d|TQ\d|PTQ\d|BF16|F16|F32|FP16|MXFP4|NVFP4)(?:_[A-Z0-9]+)*)$`)
	// llama.cpp removed these formats; Q4_0 replaced them.
	hubRemoved = regexp.MustCompile(`(?i)Q4_0_\d_\d$`)
	hubNotText = regexp.MustCompile(`(?i)(^|[-._/])(mmproj|imatrix|mtp|draft|lora|adapter)([-._/]|$)`)
)

// hubVersions groups the parts of split files and names each version after its
// quantization. Where that is not unique, the file name is the name.
func hubVersions(files []HubFile) (versions []HubVersion, unlisted int) {
	type group struct {
		stem  string
		count int
		parts map[int]HubFile
	}
	groups := map[string]*group{}
	var order []string
	for _, f := range files {
		stem, number, count := f.Path[:len(f.Path)-len(".gguf")], 1, 1
		if match := hubPart.FindStringSubmatch(f.Path); match != nil {
			stem = match[1]
			number, _ = strconv.Atoi(match[2])
			count, _ = strconv.Atoi(match[3])
		}
		if hubNotText.MatchString(stem) || hubRemoved.MatchString(stem) {
			unlisted++
			continue
		}
		key := stem + "/" + strconv.Itoa(count)
		g := groups[key]
		if g == nil {
			g = &group{stem: stem, count: count, parts: map[int]HubFile{}}
			groups[key], order = g, append(order, key)
		}
		if _, repeated := g.parts[number]; repeated || number < 1 || number > count {
			unlisted++
			continue
		}
		g.parts[number] = f
	}
	names := map[string]int{}
	for _, key := range order {
		g := groups[key]
		if g.count < 1 || g.count > hubPartLimit || len(g.parts) != g.count || len(versions) == hubVersionLimit {
			unlisted += len(g.parts)
			continue
		}
		v := HubVersion{Name: g.stem}
		if match := hubLabel.FindStringSubmatch(g.stem); match != nil {
			v.label = strings.ToUpper(match[1])
			names[v.label]++
		}
		for i := 1; i <= g.count; i++ {
			v.Files, v.Bytes = append(v.Files, g.parts[i]), v.Bytes+g.parts[i].Bytes
		}
		if v.Bytes > maxCatalogBytes {
			unlisted += len(g.parts)
			continue
		}
		versions = append(versions, v)
	}
	for i, v := range versions {
		if v.label != "" && names[v.label] == 1 {
			versions[i].Name = v.label
		}
	}
	slices.SortStableFunc(versions, func(a, b HubVersion) int {
		if a.Bytes != b.Bytes {
			return int(min(1, max(-1, a.Bytes-b.Bytes)))
		}
		return strings.Compare(a.Name, b.Name)
	})
	return versions, unlisted
}

// usualQuants is the order of choice for a model without a named version. Four
// bits with K-means blocks keep most of the quality at a quarter of the size.
var usualQuants = []string{"Q4_K_M", "UD-Q4_K_M", "Q4_K_S", "UD-Q4_K_XL", "Q4_K_L", "Q4_0", "IQ4_XS", "IQ4_NL", "Q5_K_M", "Q5_K_S", "MXFP4", "Q6_K", "Q8_0", "Q3_K_L", "Q3_K_M", "F16", "BF16"}

// Default is the version chosen when a user names none.
func (m HubModel) Default() HubVersion {
	for _, label := range usualQuants {
		if i := slices.IndexFunc(m.Versions, func(v HubVersion) bool { return v.label == label }); i >= 0 {
			return m.Versions[i]
		}
	}
	if len(m.Versions) == 0 {
		return HubVersion{}
	}
	return m.Versions[0]
}

// Suggest is the version for a request that names none: the first usual one that
// fits, then the largest other one that does. A version whose fit is unknown is
// next. When none fits it returns the default and DoesNotFit.
func (m HubModel) Suggest(c *Catalog, r Request, nodes []Node) (HubVersion, string) {
	rank := func(v HubVersion) int {
		if i := slices.Index(usualQuants, v.label); i >= 0 {
			return i
		}
		return len(usualQuants)
	}
	order := slices.Clone(m.Versions)
	slices.Reverse(order) // largest first
	slices.SortStableFunc(order, func(a, b HubVersion) int { return rank(a) - rank(b) })
	var unknown *HubVersion
	for i, v := range order {
		r.Quant = v.Name
		fit, err := c.Fit(r, nodes)
		if err == nil && fit.Verdict == Fits {
			return v, Fits
		}
		if err == nil && fit.Verdict == UnknownFit && unknown == nil {
			unknown = &order[i]
		}
	}
	if unknown != nil {
		return *unknown, UnknownFit
	}
	return m.Default(), DoesNotFit
}

// Choose finds a version by its name, in any letter case, or by one of its
// files. Without either it returns the default.
func (m HubModel) Choose(version, file string) (HubVersion, error) {
	if len(m.Versions) == 0 {
		if m.Weights || m.Unlisted == 0 {
			return HubVersion{}, hubError(HubNoGGUF, "%s has no GGUF files, and the model engine runs only GGUF. Choose a GGUF conversion of it.", m.Repository)
		}
		return HubVersion{}, hubError(HubNoGGUF, "%s has GGUF files, but none of them is a complete model that Hakopod can run.", m.Repository)
	}
	if version == "" && file == "" {
		return m.Default(), nil
	}
	for _, v := range m.Versions {
		if file != "" && slices.ContainsFunc(v.Files, func(f HubFile) bool { return f.Path == file }) || file == "" && v.Name == version {
			return v, nil
		}
	}
	for _, v := range m.Versions {
		if file == "" && (strings.EqualFold(v.Name, version) || strings.EqualFold(v.label, version)) {
			return v, nil
		}
	}
	if file != "" {
		return HubVersion{}, hubError(HubNotFound, "%s has no usable GGUF file %s.", m.Repository, file)
	}
	return HubVersion{}, hubError(HubNotFound, "%s has no version %s. Look at the model again and choose a listed version.", m.Repository, version)
}

// Source reads the GGUF header of every part of a version, returns everything a
// plan needs, and refuses a file that is cut off or that the engine cannot load.
func (h *Hub) Source(ctx context.Context, m HubModel, v HubVersion, token string) (HuggingFace, error) {
	if len(v.Files) == 0 {
		return HuggingFace{}, hubError(HubNoGGUF, "%s has no GGUF files, and the model engine runs only GGUF.", m.Repository)
	}
	headers, used, err := h.readHeaders(ctx, m.Repository, m.Commit, v.Files, token)
	if err != nil {
		return HuggingFace{}, err
	}
	found, err := describeGGUF(headers)
	if err != nil {
		return HuggingFace{}, unsupported(m.Repository, v.Name, err)
	}
	return HuggingFace{
		Repository: m.Repository, Revision: m.Revision, Commit: m.Commit, Files: v.Files,
		Architecture: found.Architecture, Kind: found.Kind, Parameters: found.Parameters, ContextLength: found.ContextLength,
		BytesPerToken: found.BytesPerToken, ActivePercent: found.ActivePercent, ChatTemplate: found.ChatTemplate,
		License: m.License, Gated: m.Gated, Private: m.Private, TokenUsed: m.TokenUsed || used,
	}, nil
}

func unsupported(repository, version string, err error) error {
	if !errors.Is(err, errGGUF) {
		return err
	}
	return hubError(HubUnsupported, "%s %s cannot run here: %s.", repository, version, strings.TrimPrefix(err.Error(), errGGUF.Error()+": "))
}

func (h *Hub) readHeaders(ctx context.Context, repository, commit string, files []HubFile, token string) ([]*ggufHeader, bool, error) {
	call, cancel := context.WithTimeout(ctx, hubHeaderTimeout)
	defer cancel()
	headers, errs, used := make([]*ggufHeader, len(files)), make([]error, len(files)), make([]bool, len(files))
	read := func(i int) {
		f, limit := files[i], int64(ggufPartLimit)
		if i == 0 {
			limit = ggufHeaderLimit
		}
		select {
		case h.readers <- struct{}{}:
			defer func() { <-h.readers }()
		case <-call.Done():
			errs[i] = call.Err()
			return
		}
		used[i], errs[i] = h.as(token, func(token string) (err error) {
			headers[i], err = h.header(call, repository, commit, f, limit, token)
			return err
		})
		if errs[i] == nil && i == 0 {
			errs[i] = headers[i].usable(len(files))
		}
		if errs[i] != nil {
			errs[i] = unsupported(repository, f.Path, errs[i])
			cancel()
		}
	}
	// The first part alone shows most of what rules a model out.
	read(0)
	var wait sync.WaitGroup
	for i := 1; i < len(files) && errs[0] == nil; i++ {
		wait.Go(func() { read(i) })
	}
	wait.Wait()
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	// The first real cause, not the cancellation that followed it.
	for _, err := range errs {
		if hubCode(err) != "" {
			return nil, false, err
		}
	}
	for _, err := range errs {
		if err != nil {
			return nil, false, hubError(HubUnreachable, "Hugging Face did not send the start of the file in time. Try again.")
		}
	}
	return headers, slices.Contains(used, true), nil
}

// header returns a file's header, from memory when the same bytes were read
// before. Access is checked each time, so what one project's token could read
// does not become visible to another.
func (h *Hub) header(ctx context.Context, repository, commit string, f HubFile, limit int64, token string) (*ggufHeader, error) {
	h.mu.Lock()
	known := h.headers[f.SHA256]
	h.mu.Unlock()
	if known != nil {
		if err := h.check(ctx, repository, commit, f, token); err != nil {
			return nil, err
		}
		return known, nil
	}
	body, err := h.open(ctx, repository, commit, f, token, 0, min(limit, f.Bytes))
	if err != nil {
		return nil, err
	}
	defer body.Close()
	found, err := readGGUF(body, f.Bytes, limit)
	if err != nil {
		if errors.Is(err, errGGUF) || ctx.Err() != nil {
			return nil, err
		}
		return nil, hubUnreachable(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.headers[f.SHA256] == nil {
		h.headers[f.SHA256], h.order, h.cached = found, append(h.order, f.SHA256), h.cached+found.kept
		for h.cached > hubHeaderCache {
			oldest := h.order[0]
			h.cached -= h.headers[oldest].kept
			delete(h.headers, oldest)
			h.order = slices.Delete(h.order, 0, 1)
		}
	}
	return found, nil
}

// errHubMoved means a file is not what it was when it was approved.
var errHubMoved = errors.New("the file changed on Hugging Face")

// check asks whether a commit still serves exactly this file, without reading it.
func (h *Hub) check(ctx context.Context, repository, commit string, f HubFile, token string) error {
	call, cancel := context.WithTimeout(ctx, hubTimeout)
	defer cancel()
	response, err := h.send(call, http.MethodHead, h.url(resolvePath(repository, commit, f.Path), nil), token, "", true)
	if err != nil {
		return err
	}
	if response.StatusCode >= 400 {
		return h.problem(call, response, repository, token)
	}
	response.Body.Close()
	if linked(response, "X-Linked-Etag") != f.SHA256 || linked(response, "X-Linked-Size") != strconv.FormatInt(f.Bytes, 10) {
		return errHubMoved
	}
	return nil
}

func linked(response *http.Response, name string) string {
	return strings.Trim(strings.TrimPrefix(response.Header.Get(name), "W/"), `"`)
}

// open starts reading length bytes of a file at offset. The Hub's download
// address expires, so every call asks for a new one.
func (h *Hub) open(ctx context.Context, repository, commit string, f HubFile, token string, offset, length int64) (io.ReadCloser, error) {
	last := offset + length - 1
	response, err := h.send(ctx, http.MethodGet, h.url(resolvePath(repository, commit, f.Path), nil), token, fmt.Sprintf("bytes=%d-%d", offset, last), false)
	if err != nil {
		return nil, err
	}
	whole := response.StatusCode == http.StatusOK && offset == 0 && length == f.Bytes && response.ContentLength == f.Bytes
	part := response.StatusCode == http.StatusPartialContent && response.Header.Get("Content-Range") == fmt.Sprintf("bytes %d-%d/%d", offset, last, f.Bytes)
	if whole || part {
		return struct {
			io.Reader
			io.Closer
		}{io.LimitReader(response.Body, length), response.Body}, nil
	}
	if response.StatusCode < 400 {
		response.Body.Close()
		return nil, hubError(HubUnreachable, "Hugging Face did not send the part of %s that Hakopod asked for.", f.Path)
	}
	return nil, h.problem(ctx, response, repository, token)
}

// Conversions lists GGUF versions of a model that others published, most
// downloaded first. They are only offered: a user chooses the publisher.
func (h *Hub) Conversions(ctx context.Context, repository string) ([]HubConversion, error) {
	if !validHubRepository(repository) {
		return nil, hubError(HubInvalid, "Enter a Hugging Face model as owner/name.")
	}
	var out []struct {
		ID        string          `json:"id"`
		Downloads int64           `json:"downloads"`
		Gated     json.RawMessage `json:"gated"`
	}
	query := url.Values{
		"filter": {"base_model:quantized:" + repository, "gguf"}, "sort": {"downloads"}, "direction": {"-1"}, "limit": {strconv.Itoa(hubConversions)},
		"expand[]": {"gated", "downloads"},
	}
	if err := h.get(ctx, h.url("/api/models", query), repository, "", &out); err != nil {
		return nil, err
	}
	found := []HubConversion{}
	for _, item := range out {
		if !validHubRepository(item.ID) || len(found) == hubConversions {
			continue
		}
		publisher, _, _ := strings.Cut(item.ID, "/")
		var gated string
		_ = json.Unmarshal(item.Gated, &gated)
		found = append(found, HubConversion{Repository: item.ID, Publisher: publisher, Downloads: max(0, item.Downloads), Gated: gated != ""})
	}
	return found, nil
}

// Digest identifies the files. For one file it is that file's SHA-256, which
// the Hub shows too. For parts it is the SHA-256 of the list that sha256sum
// prints for them.
func (s HuggingFace) Digest() string {
	if len(s.Files) == 1 {
		return s.Files[0].SHA256
	}
	list := sha256.New()
	for _, f := range s.Files {
		fmt.Fprintf(list, "%s  %s\n", f.SHA256, f.Path[strings.LastIndex(f.Path, "/")+1:])
	}
	return hex.EncodeToString(list.Sum(nil))
}

// Bytes is the size of the whole download.
func (s HuggingFace) Bytes() (total int64) {
	for _, f := range s.Files {
		total += f.Bytes
	}
	return total
}

// Locate finds where the approved files can be downloaded now. The approved
// commit is used while it exists, even when the branch has moved on. If it is
// gone, the same bytes at the current commit will do; anything else is an
// UpstreamChange, and the returned source is then what the Hub has instead.
func (h *Hub) Locate(ctx context.Context, s HuggingFace, version, token string) (HuggingFace, HubModel, error) {
	var gone error
	for _, f := range s.Files {
		_, err := h.as(token, func(token string) error { return h.check(ctx, s.Repository, s.Commit, f, token) })
		if errors.Is(err, errHubMoved) || hubCode(err) == HubNotFound {
			gone = err
			break
		}
		if err != nil {
			return s, HubModel{}, err
		}
	}
	if gone == nil {
		return s, HubModel{}, nil
	}
	m, err := h.Model(ctx, s.Repository, s.Revision, token)
	if err != nil {
		return s, HubModel{}, err
	}
	v, err := m.Choose(version, "")
	if err != nil {
		return s, HubModel{}, err
	}
	now := s
	now.Repository, now.Commit, now.Files = m.Repository, m.Commit, v.Files
	return now, m, compareDigest(s.Digest(), now.Digest())
}

// Reference is how the version is written in a plan: hf.co/owner/name:Q4_K_M.
func (s HuggingFace) Reference(version string) string {
	return HuggingFacePrefix + s.Repository + ":" + version
}

func (s HuggingFace) catalogID() string { return HuggingFacePrefix + s.Repository }

// recommendGPU is from how many parameters read per token a model is slow on a
// CPU. The catalog marks its models by hand from the same size on.
const recommendGPU = 3_000_000_000

// Entry presents a model as the catalog presents its own, so the fit check,
// suggestions and pages treat both alike.
func (s HuggingFace) Entry(versions []HubVersion) Entry {
	_, name, _ := strings.Cut(s.Repository, "/")
	e := Entry{
		ID: s.catalogID(), Name: name, Family: s.Architecture, Kind: s.Kind, Description: "From Hugging Face.", Parameters: parameterCount(s.Parameters),
		License: s.License, LicenseURL: hubAddress + "/" + s.Repository, ContextLength: s.ContextLength, Contexts: contextChoices(s.ContextLength),
		BytesPerToken: s.BytesPerToken, ActivePercent: s.ActivePercent,
	}
	if e.License == "" {
		e.License = "Not stated"
	}
	active := s.Parameters
	if s.ActivePercent > 0 {
		active = active / 100 * s.ActivePercent
	}
	e.GPURecommended = active >= recommendGPU
	for _, size := range e.Contexts {
		if size <= 8192 || e.DefaultContext == 0 {
			e.DefaultContext = size
		}
	}
	for _, v := range versions {
		need := neededMemory(v.Bytes, e.DefaultContext, e.BytesPerToken)
		e.Quants = append(e.Quants, Quant{
			Name: v.Name, Reference: s.Reference(v.Name), Digest: HuggingFace{Files: v.Files}.Digest(), DownloadBytes: v.Bytes, MinimumRAM: need, MinimumVRAM: need,
		})
	}
	return e
}

func contextChoices(length int64) []int64 {
	var out []int64
	for size := int64(2048); size <= min(length, 1<<17); size *= 2 {
		out = append(out, size)
	}
	if len(out) == 0 {
		out = []int64{length}
	}
	return out
}

func parameterCount(n int64) string {
	switch {
	case n >= 10_000_000_000:
		return strconv.FormatInt((n+500_000_000)/1_000_000_000, 10) + "B"
	case n >= 999_500_000: // which would round to 1000M
		return strings.TrimSuffix(strconv.FormatFloat(float64(n)/1e9, 'f', 1, 64), ".0") + "B"
	case n >= 1_000_000:
		return strconv.FormatInt((n+500_000)/1_000_000, 10) + "M"
	}
	return strconv.FormatInt(max(1, n/1000), 10) + "K"
}

// With returns the catalog with one more model in front. A saved model from
// Hugging Face is checked and suggested for through it.
func (c *Catalog) With(e Entry) *Catalog {
	return &Catalog{Version: c.Version, Items: append([]Entry{e}, c.Items...)}
}

// ForModel is the catalog a saved model is checked against.
func (c *Catalog) ForModel(s Selection) *Catalog {
	if s.HuggingFace == nil {
		return c
	}
	return c.With(s.HuggingFace.Entry([]HubVersion{{Name: s.Quant, Bytes: s.HuggingFace.Bytes(), Files: s.HuggingFace.Files}}))
}
