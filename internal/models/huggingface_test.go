package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/models/hubtest"
	"github.com/hakopod/hakopod/internal/outbound/outboundtest"
)

const hubSecret = "hf_TestTokenThatMustNotLeak123"

func hubFixture(t *testing.T) (*hubtest.Server, *Hub) {
	t.Helper()
	s := hubtest.New(t)
	return s, NewHubAt(s.Hub, s.Downloads)
}

func tinyRepo(commit string) hubtest.Repo {
	return hubtest.Repo{Head: commit, License: "apache-2.0", Base: "maker/tiny", Commits: map[string]map[string][]byte{commit: {
		"README.md": []byte("hello"), "tiny-Q4_K_M.gguf": hubtest.Llama("q4").Bytes(), "tiny-Q8_0.gguf": hubtest.Llama("q8").Bytes(),
		"mmproj-tiny-f16.gguf": []byte("GGUF"), "tiny.imatrix.gguf": []byte("GGUF"),
	}}, Small: []string{"README.md"}}
}

func TestParseHubReference(t *testing.T) {
	for text, want := range map[string]HubReference{
		"owner/name":                                                               {Repository: "owner/name"},
		"  hf.co/owner/Name-GGUF ":                                                 {Repository: "owner/Name-GGUF"},
		"hf.co/owner/name:Q4_K_M":                                                  {Repository: "owner/name", Version: "Q4_K_M"},
		"owner/name:UD-Q4_K_XL":                                                    {Repository: "owner/name", Version: "UD-Q4_K_XL"},
		"hf.co/owner/name:sub/model-Q8_0":                                          {Repository: "owner/name", Version: "sub/model-Q8_0"},
		"https://huggingface.co/owner/name":                                        {Repository: "owner/name"},
		"https://huggingface.co/owner/name/?a=b":                                   {Repository: "owner/name"},
		"https://huggingface.co/owner/name/tree/main":                              {Repository: "owner/name", Revision: "main"},
		"https://huggingface.co/owner/name/tree/refs%2Fpr%2F1":                     {Repository: "owner/name", Revision: "refs/pr/1"},
		"https://huggingface.co/owner/name/blob/v1.0/dir/m-Q4_0.gguf":              {Repository: "owner/name", Revision: "v1.0", File: "dir/m-Q4_0.gguf"},
		"https://huggingface.co/owner/name/resolve/main/m-Q4_0.gguf?download=true": {Repository: "owner/name", Revision: "main", File: "m-Q4_0.gguf"},
	} {
		if got, err := ParseHubReference(text); err != nil || got != want {
			t.Errorf("%q: %+v, %v", text, got, err)
		}
	}
	for _, text := range []string{
		"", "name", "/", "owner/", "/name", "owner/name/extra", "../../etc/passwd", "owner/..", "owner/a..b", "owner/a--b", "-owner/name", "owner/na me",
		"https://example.com/owner/name", "https://huggingface.co.evil.com/owner/name", "http://127.0.0.1/owner/name", "https://user@huggingface.co/owner/name",
		"https://huggingface.co:8443/owner/name", "file:///etc/passwd", "https://huggingface.co/datasets/owner/name", "https://huggingface.co/spaces/owner/name",
		"https://huggingface.co/owner/name/tree/..%2F..", "https://huggingface.co/owner/name/blob/main/%2e%2e/x", "https://huggingface.co/owner/name/blob/main/a%00b",
		"owner/name:", "owner/name:Q4 K", "owner/name:$(id)", "owner/name\n:Q4", strings.Repeat("a", 700),
	} {
		if got, err := ParseHubReference(text); err == nil || hubCode(err) != HubInvalid {
			t.Errorf("%q was accepted: %+v, %v", text, got, err)
		}
	}
}

func TestHubFollowsOnlyHuggingFaceHosts(t *testing.T) {
	h := NewHub()
	for address, want := range map[string]bool{
		"https://us.aws.cdn.hf.co/x?Signature=1": true, "https://cdn-lfs-us-1.hf.co/x": true, "https://cdn-lfs.huggingface.co:443/x": true,
		"http://cdn-lfs.huggingface.co/x": false, "https://hf.co.evil.com/x": false, "https://evilhf.co/x": false, "https://127.0.0.1/x": false,
		"https://cdn.hf.co:8443/x": false, "https://169.254.169.254/latest": false, "https://[::1]/": false, "file:///x": false,
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if h.follows(u) != want {
			t.Errorf("%s: %v", address, !want)
		}
	}
	for _, address := range []string{"https://cdn-lfs.huggingface.co/", "http://huggingface.co/", "https://huggingface.co:444/", "https://hf.co/"} {
		if u, _ := url.Parse(address); h.own(u) {
			t.Errorf("%s would receive the token", address)
		}
	}
	if u, _ := url.Parse("https://huggingface.co/x"); !h.own(u) {
		t.Error("huggingface.co would not receive the token")
	}
}

func TestHubListsVersions(t *testing.T) {
	s, h := hubFixture(t)
	s.Put("maker/tiny-GGUF", tinyRepo(hubtest.Commit("a")))
	m, err := h.Model(context.Background(), "maker/tiny-GGUF", "", hubSecret)
	if err != nil {
		t.Fatal(err)
	}
	if m.Commit != hubtest.Commit("a") || m.Revision != "main" || m.License != "apache-2.0" || m.Gated != "" || m.TokenUsed || m.Unlisted != 2 || !slices.Equal(m.BaseModels, []string{"maker/tiny"}) {
		t.Fatalf("%+v", m)
	}
	if len(m.Versions) != 2 || m.Default().Name != "Q4_K_M" {
		t.Fatalf("%+v", m.Versions)
	}
	source, err := h.Source(context.Background(), m, m.Default(), "")
	if err != nil {
		t.Fatal(err)
	}
	if source.Architecture != "llama" || source.TokenUsed || source.Digest() != m.Default().Files[0].SHA256 {
		t.Fatalf("%+v", source)
	}
	for _, r := range s.Requests() {
		if r.Authorization != "" {
			t.Fatalf("a public model was read with the token: %+v", r)
		}
	}
	e := source.Entry(m.Versions)
	if e.ID != "hf.co/maker/tiny-GGUF" || e.Name != "tiny-GGUF" || e.DefaultContext != 8192 || !slices.Equal(e.Contexts, []int64{2048, 4096, 8192}) || len(e.Quants) != 2 || e.Quants[0].Reference != "hf.co/maker/tiny-GGUF:"+e.Quants[0].Name {
		t.Fatalf("%+v", e)
	}
	s2, fit, err := Default().With(e).Resolve(Request{Name: "tiny", CatalogID: e.ID, Quant: "Q4_K_M"}, []Node{fitServer("worker-1", 16, 4)}, nil)
	if err != nil || fit.Verdict != Fits || s2.Digest != source.Digest() || s2.Context != 8192 {
		t.Fatalf("%+v %+v %v", s2, fit, err)
	}
}

func TestHubVersionNames(t *testing.T) {
	file := func(path string, size int64) HubFile {
		return HubFile{Path: path, Bytes: size, SHA256: hubtest.SHA([]byte(path))}
	}
	versions, unlisted := hubVersions([]HubFile{
		file("m-Q4_K_M.gguf", 40), file("m-UD-Q4_K_M.gguf", 41), file("m.q8_0.gguf", 80), file("Q6_K/m-Q6_K-00002-of-00002.gguf", 30), file("Q6_K/m-Q6_K-00001-of-00002.gguf", 31),
		file("m-BF16.gguf", 160), file("m-Q4_0_4_4.gguf", 39), file("mmproj-F16.gguf", 3), file("small-IQ4_XS.gguf", 5), file("large-IQ4_XS.gguf", 50), file("plain.gguf", 7),
		file("m-Q5_K_M-00001-of-00003.gguf", 1), file("m-Q2_K-00001-of-99999.gguf", 1), file("m-Q3_K-00003-of-00002.gguf", 1),
	})
	got := []string{}
	for _, v := range versions {
		got = append(got, fmt.Sprintf("%s=%d/%d", v.Name, v.Bytes, len(v.Files)))
	}
	want := []string{"small-IQ4_XS=5/1", "plain=7/1", "Q4_K_M=40/1", "UD-Q4_K_M=41/1", "large-IQ4_XS=50/1", "Q6_K=61/2", "Q8_0=80/1", "BF16=160/1"}
	if !slices.Equal(got, want) || unlisted != 5 {
		t.Fatalf("%v, %d unlisted", got, unlisted)
	}
	if versions[5].Files[0].Path != "Q6_K/m-Q6_K-00001-of-00002.gguf" {
		t.Fatalf("the parts are out of order: %+v", versions[5].Files)
	}
	m := HubModel{Repository: "a/b", Versions: versions}
	for name, want := range map[string]string{"": "Q4_K_M", "q8_0": "Q8_0", "ud-q4_k_m": "UD-Q4_K_M", "plain": "plain"} {
		if v, err := m.Choose(name, ""); err != nil || v.Name != want {
			t.Errorf("%q: %s, %v", name, v.Name, err)
		}
	}
	if v, err := m.Choose("", "Q6_K/m-Q6_K-00002-of-00002.gguf"); err != nil || v.Name != "Q6_K" {
		t.Errorf("%s, %v", v.Name, err)
	}
	if _, err := m.Choose("Q9", ""); hubCode(err) != HubNotFound {
		t.Error(err)
	}
}

func TestHubAccess(t *testing.T) {
	s, h := hubFixture(t)
	gated, private := tinyRepo(hubtest.Commit("a")), tinyRepo(hubtest.Commit("b"))
	gated.Gated, private.Private = "manual", true
	s.Put("maker/gated", gated)
	s.Put("maker/private", private)
	s.Put("maker/public", tinyRepo(hubtest.Commit("c")))
	s.Token(hubSecret, "maker/gated", "maker/private")
	s.Token("hf_valid_without_access")
	source := func(repository, revision, token string) (HuggingFace, error) {
		m, err := h.Model(context.Background(), repository, revision, token)
		if err != nil {
			return HuggingFace{}, err
		}
		v, err := m.Choose("", "")
		if err != nil {
			return HuggingFace{}, err
		}
		return h.Source(context.Background(), m, v, token)
	}
	for name, test := range map[string]struct {
		repository, revision, token string
		code                        HubErrorCode
	}{
		"gated":                       {"maker/gated", "", hubSecret, ""},
		"private":                     {"maker/private", "", hubSecret, ""},
		"gated, no token":             {"maker/gated", "", "", HubTokenRequired},
		"gated, wrong token":          {"maker/gated", "", "hf_wrong_token", HubTokenRefused},
		"gated, terms not accepted":   {"maker/gated", "", "hf_valid_without_access", HubTermsRequired},
		"private, no token":           {"maker/private", "", "", HubNotFound},
		"private, wrong token":        {"maker/private", "", "hf_wrong_token", HubTokenRefused},
		"private, no access":          {"maker/private", "", "hf_valid_without_access", HubNotFound},
		"missing":                     {"maker/missing", "", "", HubNotFound},
		"missing revision":            {"maker/public", "v9", "", HubNotFound},
		"invalid name":                {"maker/../x", "", "", HubInvalid},
		"invalid revision":            {"maker/public", "a/../b", "", HubInvalid},
		"public with a revoked token": {"maker/public", "", "hf_wrong_token", ""},
	} {
		got, err := source(test.repository, test.revision, test.token)
		if hubCode(err) != test.code || test.code == "" && err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err != nil && strings.Contains(err.Error(), test.token) && test.token != "" {
			t.Errorf("%s: the error shows the token: %v", name, err)
		}
		if err == nil && got.TokenUsed != (test.repository != "maker/public") {
			t.Errorf("%s: token used: %v", name, got.TokenUsed)
		}
	}
	for _, r := range s.Requests() {
		if r.Authorization != "" && r.Host != s.Hub.Host {
			t.Fatalf("the token went to %s", r.Host)
		}
	}
	// The header is in memory now. Someone without access must still not see it.
	if _, err := source("maker/gated", "", ""); hubCode(err) != HubTokenRequired {
		t.Fatalf("a gated file's facts were shown from memory: %v", err)
	}
}

func TestHubSaysWhetherATokenWasConfirmed(t *testing.T) {
	s, h := hubFixture(t)
	s.Token(hubSecret)
	if confirmed, err := h.CheckToken(context.Background(), hubSecret); err != nil || !confirmed {
		t.Fatal(confirmed, err)
	}
	if confirmed, err := h.CheckToken(context.Background(), "hf_unknown_token"); hubCode(err) != HubTokenRefused || confirmed {
		t.Fatal(confirmed, err)
	}
	for _, status := range []int{403, 429, 500, 503} {
		s.Intercept(func(w http.ResponseWriter, _ *http.Request, _ bool) bool { w.WriteHeader(status); return true })
		if confirmed, err := h.CheckToken(context.Background(), "hf_unknown_token"); err != nil || confirmed {
			t.Errorf("%d: %v, %v", status, confirmed, err)
		}
	}
	address := *s.Hub
	address.Host = "127.0.0.1:1"
	if confirmed, err := NewHubAt(&address, &address).CheckToken(context.Background(), hubSecret); err != nil || confirmed {
		t.Error(confirmed, err)
	}
}

func TestParameterCount(t *testing.T) {
	for n, want := range map[int64]string{500: "1K", 4096: "4K", 134_515_008: "135M", 999_400_000: "999M", 999_900_000: "1B", 1_250_000_000: "1.2B", 9_990_000_000: "10B", 70_500_000_000: "71B"} {
		if got := parameterCount(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

func TestHubSuggestsAVersionThatFits(t *testing.T) {
	version := func(label string, gib int64) HubVersion {
		return HubVersion{Name: label, label: label, Bytes: gib << 30, Files: []HubFile{{}}}
	}
	m := HubModel{Versions: []HubVersion{version("Q2_K", 2), version("IQ3_M", 3), version("Q3_K_M", 4), version("Q4_K_M", 6), version("Q8_0", 10)}}
	c := Default().With(HuggingFace{Repository: "maker/tiny", Kind: kindChat, Parameters: 8e9, ContextLength: 8192, BytesPerToken: 1000}.Entry(m.Versions))
	for gib, want := range map[int64]string{64: "Q4_K_M fits", 7: "Q3_K_M fits", 5: "IQ3_M fits", 4: "Q2_K fits", 1: "Q4_K_M does_not_fit"} {
		node := Node{Name: "n", Ready: true, MemoryBytes: gib << 30, CPUMillis: 4000, DiskFreeBytes: 1 << 40}
		request := Request{Name: "m", CatalogID: "hf.co/maker/tiny", ParallelRequests: 1}
		v, verdict := m.Suggest(c, request, []Node{node})
		if got := v.Name + " " + verdict; got != want {
			t.Errorf("%d GiB: %s, want %s", gib, got, want)
		}
		if node.MemoryUsed = -1; gib == 7 {
			if v, verdict = m.Suggest(c, request, []Node{node}); v.Name != "Q3_K_M" || verdict != UnknownFit {
				t.Errorf("without measurements: %s %s", v.Name, verdict)
			}
		}
	}
	_, fit, err := c.Resolve(Request{Name: "m", CatalogID: "hf.co/maker/tiny", Quant: "Q4_K_M"}, []Node{{Name: "n", Ready: true, MemoryBytes: 1 << 30, CPUMillis: 4000, DiskFreeBytes: 1 << 40}}, nil)
	if err != nil || !strings.HasPrefix(fit.Suggestion.Message, "No version of this model is known to fit") {
		t.Errorf("%+v, %v", fit.Suggestion, err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Hugging Face's file storage is another destination than the site the token was
// saved for, although it belongs to the same company.
func TestHubTokenGoesOnlyToHuggingFace(t *testing.T) {
	for target, wanted := range map[string]string{
		"https://huggingface.co/renamed/tiny":             "Bearer " + hubSecret,
		"https://cdn-lfs.huggingface.co/file?Signature=x": "",
		"https://cas-bridge.xethub.hf.co/file":            "",
		"https://hf.co/maker/tiny":                        "",
		"https://huggingface.co:443/maker/tiny":           "",
		"https://huggingface.co:8443/maker/tiny":          "refused",
		"http://huggingface.co/maker/tiny":                "refused",
		"https://huggingface.co.example.com/file":         "refused",
		"https://nothuggingface.co/file":                  "refused",
		"https://user@huggingface.co/file":                "refused",
		"https://10.0.0.1/file":                           "refused",
	} {
		var seen []*http.Request
		h := newHub(NewHub().address, roundTrip(func(r *http.Request) (*http.Response, error) {
			seen = append(seen, r)
			answer := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
			if len(seen) == 1 {
				answer.StatusCode, answer.Header = http.StatusFound, http.Header{"Location": {target}}
			}
			return answer, nil
		}), hubFollows)
		_, err := h.send(context.Background(), http.MethodGet, h.url("/maker/tiny", nil), hubSecret, "", false)
		if seen[0].Header.Get("Authorization") != "Bearer "+hubSecret {
			t.Fatal("huggingface.co did not get the token")
		}
		if wanted == "refused" {
			if err == nil || len(seen) != 1 || strings.Contains(err.Error(), hubSecret) {
				t.Errorf("%s: %d requests, %v", target, len(seen), err)
			}
			continue
		}
		if err != nil || len(seen) != 2 {
			t.Errorf("%s: %d requests, %v", target, len(seen), err)
			continue
		}
		if got := seen[1].Header.Get("Authorization"); got != wanted {
			t.Errorf("%s got the header %q", target, got)
		}
		for name, values := range seen[1].Header {
			if wanted == "" && strings.Contains(strings.Join(values, " ")+seen[1].URL.String(), hubSecret) {
				t.Errorf("%s got the token in %s", target, name)
			}
		}
	}
}

func TestHubConnectsOnlyToPublicAddresses(t *testing.T) {
	check := func(address string) error {
		return hubDialer().Control("tcp", netip.AddrPortFrom(netip.MustParseAddr(address), 443).String(), nil)
	}
	for _, address := range slices.Concat(outboundtest.Never, outboundtest.Denied) {
		if check(address) == nil {
			t.Errorf("%s is accepted", address)
		}
	}
	for _, address := range outboundtest.Public {
		if err := check(address); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
}

func TestHubErrors(t *testing.T) {
	s, h := hubFixture(t)
	s.Put("maker/tiny", tinyRepo(hubtest.Commit("a")))
	answer := func(status int, header http.Header, body string) func(http.ResponseWriter, *http.Request, bool) bool {
		return func(w http.ResponseWriter, _ *http.Request, _ bool) bool {
			for name, values := range header {
				w.Header()[name] = values
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return true
		}
	}
	for name, test := range map[string]struct {
		intercept func(http.ResponseWriter, *http.Request, bool) bool
		code      HubErrorCode
	}{
		"rate limited":        {answer(429, nil, ""), HubRateLimited},
		"broken":              {answer(503, nil, "upstream"), HubUnreachable},
		"a login page":        {answer(200, nil, "<html>"), HubUnreachable},
		"redirect elsewhere":  {answer(302, http.Header{"Location": {"http://169.254.169.254/latest/meta-data"}}, ""), HubUnreachable},
		"redirect to a file":  {answer(302, http.Header{"Location": {"file:///etc/passwd"}}, ""), HubUnreachable},
		"redirect with login": {answer(302, http.Header{"Location": {"https://a:b@huggingface.co/"}}, ""), HubUnreachable},
		"redirect nowhere":    {answer(302, nil, ""), HubUnreachable},
		"redirect loop":       {answer(307, http.Header{"Location": {"/api/models/maker/tiny"}}, ""), HubUnreachable},
		"too large":           {answer(200, nil, `{"id":"`+strings.Repeat("a", hubBodyLimit)+`"}`), HubUnsupported},
		"hostile name":        {answer(200, nil, `{"id":"../../etc","sha":"`+hubtest.Commit("a")+`"}`), HubUnsupported},
		"no commit":           {answer(200, nil, `{"id":"maker/tiny","sha":"main"}`), HubUnsupported},
		"wrong types":         {answer(200, nil, `{"id":5}`), HubUnreachable},
	} {
		s.Intercept(test.intercept)
		if m, err := h.Model(context.Background(), "maker/tiny", "", ""); hubCode(err) != test.code {
			t.Errorf("%s: %+v, %v", name, m, err)
		}
	}
	s.Intercept(nil)
	gone, _ := url.Parse("http://127.0.0.1:1")
	if _, err := NewHubAt(gone, gone).Model(context.Background(), "maker/tiny", "", ""); hubCode(err) != HubUnreachable {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.Model(ctx, "maker/tiny", "", ""); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestHubFollowsARename(t *testing.T) {
	s, h := hubFixture(t)
	s.Put("newmaker/tiny", tinyRepo(hubtest.Commit("a")))
	s.Rename("maker/tiny", "newmaker/tiny")
	m, err := h.Model(context.Background(), "maker/tiny", "", "")
	if err != nil || m.Repository != "newmaker/tiny" {
		t.Fatalf("%+v, %v", m, err)
	}
}

func TestHubIgnoresUnusableListings(t *testing.T) {
	s, h := hubFixture(t)
	repo := hubtest.Repo{Head: hubtest.Commit("a"), Commits: map[string]map[string][]byte{hubtest.Commit("a"): {
		"small-Q4_0.gguf": []byte("GGUF"), "a b?-Q4_0.gguf": []byte("GGUF"), "../up-Q4_0.gguf": []byte("GGUF"), "in/../../up-Q5_0.gguf": []byte("GGUF"), "in/./up-Q6_K.gguf": []byte("GGUF"), "model.safetensors": []byte("x"),
	}}, Small: []string{"small-Q4_0.gguf"}}
	s.Put("maker/odd", repo)
	m, err := h.Model(context.Background(), "maker/odd", "", "")
	if err != nil || len(m.Versions) != 0 || m.Unlisted != 5 || !m.Weights {
		t.Fatalf("%+v, %v", m, err)
	}
	if _, err := m.Choose("", ""); hubCode(err) != HubNoGGUF {
		t.Fatal(err)
	}
}

func TestHubOffersConversions(t *testing.T) {
	s, h := hubFixture(t)
	s.Conversion("maker/tiny", "other/tiny-GGUF", 500, false)
	s.Conversion("maker/tiny", "third/tiny-GGUF", 20, "auto")
	s.Conversion("maker/tiny", "https://evil", 9000, false)
	found, err := h.Conversions(context.Background(), "maker/tiny")
	want := []HubConversion{{Repository: "other/tiny-GGUF", Publisher: "other", Downloads: 500}, {Repository: "third/tiny-GGUF", Publisher: "third", Downloads: 20, Gated: true}}
	if err != nil || !slices.Equal(found, want) {
		t.Fatalf("%+v, %v", found, err)
	}
}

func TestHubRefusesBadFiles(t *testing.T) {
	s, h := hubFixture(t)
	good := hubtest.Llama("x").Bytes()
	split := func(no, count uint16, tensors int32) hubtest.File {
		return hubtest.Llama("s").Set("split.no", no).Set("split.count", count).Set("split.tensors.count", tensors)
	}
	for name, test := range map[string]struct {
		files map[string][]byte
		cause string
	}{
		"cut off":            {map[string][]byte{"m-Q4_0.gguf": good[:len(good)-10]}, "cut off"},
		"not a model":        {map[string][]byte{"m-Q4_0.gguf": []byte("<html>not found</html>")}, "does not start"},
		"foreign parts":      {map[string][]byte{"m-Q4_0-00001-of-00002.gguf": split(0, 2, 2).Bytes(), "m-Q4_0-00002-of-00002.gguf": good}, "belong together"},
		"parts swapped":      {map[string][]byte{"m-Q4_0-00001-of-00002.gguf": split(1, 2, 2).Bytes(), "m-Q4_0-00002-of-00002.gguf": split(0, 2, 2).Bytes()}, "belong together"},
		"a part alone":       {map[string][]byte{"m-Q4_0.gguf": split(0, 2, 2).Bytes()}, "2 parts"},
		"tensors missing":    {map[string][]byte{"m-Q4_0-00001-of-00002.gguf": split(0, 2, 9).Bytes(), "m-Q4_0-00002-of-00002.gguf": split(1, 2, 9).Bytes()}, "all of the model"},
		"engine cannot load": {map[string][]byte{"m-Q4_0.gguf": hubtest.Llama("a").Set("general.architecture", "whisper").Bytes()}, "whisper"},
	} {
		s.Put("maker/bad", hubtest.Repo{Head: hubtest.Commit("a"), Commits: map[string]map[string][]byte{hubtest.Commit("a"): test.files}})
		m, err := h.Model(context.Background(), "maker/bad", "", "")
		if err != nil {
			t.Fatal(name, err)
		}
		_, err = h.Source(context.Background(), m, m.Default(), "")
		if hubCode(err) != HubUnsupported || !strings.Contains(err.Error(), test.cause) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s.Put("maker/split", hubtest.Repo{Head: hubtest.Commit("a"), Commits: map[string]map[string][]byte{hubtest.Commit("a"): {
		"m-Q4_0-00001-of-00002.gguf": split(0, 2, 2).Bytes(), "m-Q4_0-00002-of-00002.gguf": split(1, 2, 2).Bytes()}}})
	m, _ := h.Model(context.Background(), "maker/split", "", "")
	source, err := h.Source(context.Background(), m, m.Default(), "")
	if err != nil || len(source.Files) != 2 || source.Parameters != 8192 || source.Digest() == source.Files[0].SHA256 {
		t.Fatalf("%+v, %v", source, err)
	}
}

func TestHubReadsOnlyTheStartOfAFile(t *testing.T) {
	s, h := hubFixture(t)
	s.Put("maker/tiny", tinyRepo(hubtest.Commit("a")))
	m, err := h.Model(context.Background(), "maker/tiny", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for name, reply := range map[string]func(http.ResponseWriter){
		"another range": func(w http.ResponseWriter) { w.Header().Set("Content-Range", "bytes 5-9/10"); w.WriteHeader(206) },
		"another size":  func(w http.ResponseWriter) { w.Header().Set("Content-Range", "bytes 0-9/10"); w.WriteHeader(206) },
		"an empty page": func(w http.ResponseWriter) { w.WriteHeader(200) },
	} {
		s.Intercept(func(w http.ResponseWriter, _ *http.Request, download bool) bool {
			if download {
				reply(w)
			}
			return download
		})
		if _, err := h.Source(context.Background(), m, m.Default(), ""); hubCode(err) != HubUnreachable {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHubHeadersInMemoryAreBounded(t *testing.T) {
	s, h := hubFixture(t)
	look := func(name string, files map[string][]byte) error {
		s.Put(name, hubtest.Repo{Head: hubtest.Commit("a"), Commits: map[string]map[string][]byte{hubtest.Commit("a"): files}})
		m, err := h.Model(context.Background(), name, "", "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.Source(context.Background(), m, m.Default(), "")
		return err
	}
	full := func(seed string) hubtest.File {
		f := hubtest.Llama(seed)
		for i := range 28 { // about 230 KB in memory, just under the limit of one header
			f.Pairs = append(f.Pairs, hubtest.Pair{Key: fmt.Sprintf("x.%d", i), Value: make([]bool, 1024)})
		}
		return f
	}
	for i := range 30 {
		if err := look("maker/full", map[string][]byte{"m-Q4_0.gguf": full(strconv.Itoa(i)).Bytes()}); err != nil {
			t.Fatal(err)
		}
	}
	var held int64
	for _, sha := range h.order {
		held += h.headers[sha].kept
	}
	if held != h.cached || held > hubHeaderCache || held < hubHeaderCache/2 || len(h.headers) != len(h.order) || len(h.order) >= 30 {
		t.Fatalf("%d headers of %d bytes, counted %d", len(h.headers), held, h.cached)
	}

	// A split model that the first part rules out is not read any further.
	parts := map[string][]byte{}
	for i := range 32 {
		parts[fmt.Sprintf("m-Q4_0-%05d-of-00032.gguf", i+1)] = hubtest.Llama(strconv.Itoa(i)).Set("split.no", uint16(i)).Set("split.count", uint16(32)).
			Set("split.tensors.count", int32(32)).Set("general.architecture", "whisper").Bytes()
	}
	before := len(s.Requests())
	err := look("maker/split", parts)
	downloads := 0
	for _, r := range s.Requests()[before:] {
		if r.Host == s.Downloads.Host {
			downloads++
		}
	}
	if hubCode(err) != HubUnsupported || downloads != 1 {
		t.Fatalf("%d parts were read: %v", downloads, err)
	}
	// Later parts have no word list, so less of them is read.
	size := ggufPartLimit + 1<<20
	big := func(no int) []byte {
		return append(hubtest.Llama(strconv.Itoa(no)).Set("split.no", uint16(no)).Set("split.count", uint16(2)).Set("split.tensors.count", int32(2)).Bytes(), make([]byte, size)...)
	}
	before = len(s.Requests())
	if err := look("maker/two", map[string][]byte{"m-Q4_0-00001-of-00002.gguf": big(0), "m-Q4_0-00002-of-00002.gguf": big(1)}); err != nil {
		t.Fatal(err)
	}
	var ranges []string
	for _, r := range s.Requests()[before:] {
		if r.Host == s.Downloads.Host {
			ranges = append(ranges, r.Range)
		}
	}
	if len(ranges) != 2 || ranges[1] != fmt.Sprintf("bytes=0-%d", ggufPartLimit-1) {
		t.Fatal(ranges)
	}
}

func TestHubLocate(t *testing.T) {
	s, h := hubFixture(t)
	repo := tinyRepo(hubtest.Commit("a"))
	s.Put("maker/tiny", repo)
	ctx := context.Background()
	m, err := h.Model(ctx, "maker/tiny", "", "")
	if err != nil {
		t.Fatal(err)
	}
	approved, err := h.Source(ctx, m, m.Default(), "")
	if err != nil {
		t.Fatal(err)
	}
	other := map[string][]byte{"tiny-Q4_K_M.gguf": hubtest.Llama("newer").Bytes()}
	// The branch moved, and the approved commit is still there.
	repo.Commits[hubtest.Commit("b")] = other
	repo.Head = hubtest.Commit("b")
	s.Put("maker/tiny", repo)
	if now, _, err := h.Locate(ctx, approved, "Q4_K_M", ""); err != nil || now.Commit != hubtest.Commit("a") {
		t.Fatalf("%+v, %v", now, err)
	}
	// The commit is gone, and the same bytes are in a new one.
	s.Put("maker/tiny", hubtest.Repo{Head: hubtest.Commit("c"), Commits: map[string]map[string][]byte{hubtest.Commit("c"): repo.Commits[hubtest.Commit("a")]}})
	if now, _, err := h.Locate(ctx, approved, "Q4_K_M", ""); err != nil || now.Commit != hubtest.Commit("c") || now.Digest() != approved.Digest() {
		t.Fatalf("%+v, %v", now, err)
	}
	// Another file of the same size took its place, in the approved commit itself.
	swapped := bytes.Clone(repo.Commits[hubtest.Commit("a")]["tiny-Q4_K_M.gguf"])
	swapped[len(swapped)-1]++
	s.Put("maker/tiny", hubtest.Repo{Head: hubtest.Commit("a"), Commits: map[string]map[string][]byte{hubtest.Commit("a"): {"tiny-Q4_K_M.gguf": swapped}}})
	var change *UpstreamChange
	if _, _, err := h.Locate(ctx, approved, "Q4_K_M", ""); !errors.As(err, &change) || change.Found != hubtest.SHA(swapped) {
		t.Fatalf("a file of the same size was taken for the approved one: %v", err)
	}
	// Only different bytes are left.
	s.Put("maker/tiny", hubtest.Repo{Head: hubtest.Commit("b"), Commits: map[string]map[string][]byte{hubtest.Commit("b"): other}})
	now, _, err := h.Locate(ctx, approved, "Q4_K_M", "")
	if !errors.As(err, &change) || change.Found != hubtest.SHA(other["tiny-Q4_K_M.gguf"]) || now.Digest() != change.Found {
		t.Fatalf("%+v, %v", now, err)
	}
	s.Remove("maker/tiny")
	if _, _, err := h.Locate(ctx, approved, "Q4_K_M", ""); hubCode(err) != HubNotFound {
		t.Fatal(err)
	}
}

// volume stands in for the engine's container: it does what each script says.
type volume struct {
	t        *testing.T
	mu       sync.Mutex
	partial  map[string][]byte
	blobs    map[string][]byte
	done     map[string]bool
	created  map[string]map[string]string
	commands [][]string
	fail     func(script string) error // before the command runs
	corrupt  bool
}

func newVolume(t *testing.T) *volume {
	return &volume{t: t, partial: map[string][]byte{}, blobs: map[string][]byte{}, done: map[string]bool{}, created: map[string]map[string]string{}}
}

func (v *volume) exec(ctx context.Context, command []string, in io.Reader, out io.Writer) error {
	if len(command) < 4 || command[0] != "sh" || command[1] != "-c" || command[3] != "hakopod" {
		v.t.Errorf("unexpected command %q", command)
	}
	script, args := command[2], command[4:]
	v.mu.Lock()
	v.commands = append(v.commands, command)
	fail := v.fail
	v.mu.Unlock()
	if fail != nil {
		if err := fail(script); err != nil {
			return err
		}
	}
	var data []byte
	var broken error
	if in != nil {
		data, broken = io.ReadAll(in)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	switch script {
	case hubStateScript:
		word, size := "none", 0
		if blob, ok := v.blobs[args[0]]; ok {
			word, size = "done", len(blob)
		} else if part, ok := v.partial[args[0]]; ok {
			word, size = "partial", len(part)
		}
		fmt.Fprintln(out, word, size)
	case hubCleanScript:
		for sum := range v.done {
			if !slices.Contains(args, sum) {
				delete(v.done, sum)
				delete(v.blobs, sum)
			}
		}
		for sum := range v.partial {
			if !slices.Contains(args, sum) {
				delete(v.partial, sum)
			}
		}
	case hubWriteScript:
		offset, err := strconv.Atoi(args[1])
		if err != nil || offset > len(v.partial[args[0]]) {
			v.t.Errorf("wrote at %s of %d", args[1], len(v.partial[args[0]]))
			return errors.New("bad offset")
		}
		if v.corrupt && len(data) > 0 {
			data[0]++
		}
		kept := v.partial[args[0]]
		joined := append(slices.Clone(kept[:offset]), data...)
		if len(kept) > len(joined) {
			joined = append(joined, kept[len(joined):]...)
		}
		v.partial[args[0]] = joined
	case hubHashScript:
		fmt.Fprintln(out, hubtest.SHA(v.partial[args[0]])+"  -")
	case hubDropScript:
		delete(v.partial, args[0])
	case hubKeepScript:
		v.done[args[0]], v.blobs[args[0]] = true, v.partial[args[0]]
		delete(v.partial, args[0])
	default:
		v.t.Errorf("unknown script %q", script)
	}
	_ = broken
	return ctx.Err()
}

func (v *volume) dial(t *testing.T) Dial {
	return engineServer(t, map[string]http.HandlerFunc{
		"/api/version": engineReply(200, `{"version":"0.40.26"}`),
		"/api/ps":      engineReply(200, `{"models":[]}`),
		"/api/tags": func(w http.ResponseWriter, _ *http.Request) {
			v.mu.Lock()
			defer v.mu.Unlock()
			list := []ollamaModel{}
			for name := range v.created {
				list = append(list, ollamaModel{Name: name, Digest: "sha256:of-the-manifest"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"models": list})
		},
		"/api/create": func(w http.ResponseWriter, r *http.Request) {
			var in importRequest
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
			v.mu.Lock()
			defer v.mu.Unlock()
			for name, digest := range in.Files {
				if v.blobs[strings.TrimPrefix(digest, "sha256:")] == nil {
					t.Errorf("imported %s before it was there", name)
				}
			}
			v.created[in.Model] = in.Files
			_, _ = io.WriteString(w, `{"status":"success"}`)
		},
	})
}

func hubDownloadFixture(t *testing.T, parts int) (*hubtest.Server, *Hub, *volume, Selection) {
	t.Helper()
	s, h := hubFixture(t)
	old := hubChunk
	hubChunk = 5000
	t.Cleanup(func() { hubChunk = old })
	engineShorten(t, &hubRetryPause, time.Millisecond)
	files := map[string][]byte{"tiny-Q4_K_M.gguf": hubtest.Llama("q4").Bytes()}
	if parts > 1 {
		files = map[string][]byte{}
		for i := range parts {
			f := hubtest.Llama("p" + strconv.Itoa(i))
			files[fmt.Sprintf("tiny-Q4_K_M-%05d-of-%05d.gguf", i+1, parts)] = f.Set("split.no", uint16(i)).Set("split.count", uint16(parts)).Set("split.tensors.count", int32(parts)).Bytes()
		}
	}
	s.Put("maker/tiny", hubtest.Repo{Head: hubtest.Commit("a"), Private: true, Commits: map[string]map[string][]byte{hubtest.Commit("a"): files}})
	s.Token(hubSecret, "maker/tiny")
	m, err := h.Model(context.Background(), "maker/tiny", "", hubSecret)
	if err != nil {
		t.Fatal(err)
	}
	source, err := h.Source(context.Background(), m, m.Default(), hubSecret)
	if err != nil {
		t.Fatal(err)
	}
	selection := engineSelection()
	selection.CatalogID, selection.Quant, selection.Reference, selection.Digest, selection.HuggingFace = "hf.co/maker/tiny", "Q4_K_M", source.Reference("Q4_K_M"), source.Digest(), &source
	return s, h, newVolume(t), selection
}

func TestHubDownload(t *testing.T) {
	for _, parts := range []int{1, 3} {
		s, h, v, selection := hubDownloadFixture(t, parts)
		dial := v.dial(t)
		v.done["old"], v.blobs["old"], v.partial["older"] = true, []byte("x"), []byte("y")
		var seen []Progress
		if err := h.Download(context.Background(), v.exec, dial, selection, hubSecret, func(p Progress) { seen = append(seen, p) }); err != nil {
			t.Fatal(err)
		}
		total := selection.HuggingFace.Bytes()
		for i, p := range seen {
			if p.TotalBytes != total || i > 0 && p.CompletedBytes < seen[i-1].CompletedBytes {
				t.Fatalf("progress %+v", seen)
			}
		}
		if last := seen[len(seen)-1]; last.CompletedBytes != total || len(v.partial) != 0 || len(v.blobs) != parts {
			t.Fatalf("%+v, %d partial, %d blobs", last, len(v.partial), len(v.blobs))
		}
		files := v.created["hakopod-hf:"+selection.Digest]
		name := "model.gguf"
		if parts > 1 {
			name = "model-00001-of-00003.gguf"
		}
		if len(files) != parts || files[name] != "sha256:"+selection.HuggingFace.Files[0].SHA256 {
			t.Fatalf("%+v", files)
		}
		observed, err := (Ollama{}).Observe(context.Background(), dial, selection)
		if err != nil || !observed.Present || observed.Digest != selection.Digest {
			t.Fatalf("%+v, %v", observed, err)
		}
		// It is there now, so nothing is asked for again.
		before := len(s.Requests())
		if err := h.Download(context.Background(), v.exec, dial, selection, hubSecret, nil); err != nil || len(s.Requests()) != before {
			t.Fatalf("%v, %d requests", err, len(s.Requests())-before)
		}
		sent := false
		for _, r := range s.Requests() {
			if r.Authorization != "" && r.Host != s.Hub.Host {
				t.Fatalf("the token went to the download host: %+v", r)
			}
			sent = sent || r.Authorization == "Bearer "+hubSecret
		}
		if !sent {
			t.Fatal("the token was not used")
		}
		for _, command := range v.commands {
			if text := strings.Join(command, " "); strings.Contains(text, hubSecret) || strings.Contains(text, "Signature") {
				t.Fatalf("a command shows a credential: %s", text)
			}
		}
	}
}

func TestHubDownloadResumes(t *testing.T) {
	s, h, v, selection := hubDownloadFixture(t, 1)
	dial := v.dial(t)
	file := selection.HuggingFace.Files[0]
	broken := 0
	s.Intercept(func(w http.ResponseWriter, r *http.Request, download bool) bool {
		// The second part stops early, once.
		if download && strings.HasPrefix(r.Header.Get("Range"), "bytes=5000-") && broken < 1 {
			broken++
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 5000-9999/%d", file.Bytes))
			w.Header().Set("Content-Length", "5000")
			w.WriteHeader(206)
			_, _ = w.Write(hubtest.Llama("q4").Bytes()[5000:6000])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		return false
	})
	if err := h.Download(context.Background(), v.exec, dial, selection, hubSecret, nil); err != nil {
		t.Fatal(err)
	}
	ranges := []string{}
	for _, r := range s.Requests() {
		if r.Host == s.Downloads.Host {
			ranges = append(ranges, r.Range)
		}
	}
	if !slices.Contains(ranges, "bytes=6000-10999") {
		t.Fatalf("it did not continue at byte 6000: %v", ranges)
	}

	// A new control plane finds what an earlier one left.
	_, h, v, selection = hubDownloadFixture(t, 1)
	file = selection.HuggingFace.Files[0]
	v.partial[file.SHA256] = hubtest.Llama("q4").Bytes()[:file.Bytes-10]
	var first Progress
	if err := h.Download(context.Background(), v.exec, v.dial(t), selection, hubSecret, func(p Progress) {
		if first.TotalBytes == 0 {
			first = p
		}
	}); err != nil || first.CompletedBytes != file.Bytes-10 {
		t.Fatalf("%+v, %v", first, err)
	}
}

func TestHubDownloadFailures(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*hubtest.Server, *volume, *Selection)
		want   error
	}{
		"revoked token":  {func(s *hubtest.Server, _ *volume, _ *Selection) { s.Revoke(hubSecret) }, ErrAccess},
		"removed":        {func(s *hubtest.Server, _ *volume, _ *Selection) { s.Remove("maker/tiny") }, ErrAccess},
		"other checksum": {func(_ *hubtest.Server, v *volume, _ *Selection) { v.corrupt = true }, ErrDownload},
		"not approved":   {func(_ *hubtest.Server, _ *volume, s *Selection) { s.Digest = strings.Repeat("0", 64) }, ErrUpstreamDigest},
		"disk full": {func(_ *hubtest.Server, v *volume, _ *Selection) {
			v.fail = func(script string) error {
				if script == hubWriteScript {
					return errors.New("command terminated with exit code 1: dd: error writing: No space left on device")
				}
				return nil
			}
		}, ErrDiskFull},
		"no container": {func(_ *hubtest.Server, v *volume, _ *Selection) {
			v.fail = func(string) error { return errors.New("pod not found") }
		}, ErrEngineUnreachable},
		"hub down": {func(s *hubtest.Server, _ *volume, _ *Selection) {
			s.Intercept(func(w http.ResponseWriter, _ *http.Request, _ bool) bool { w.WriteHeader(502); return true })
		}, ErrDownload},
	} {
		s, h, v, selection := hubDownloadFixture(t, 1)
		test.change(s, v, &selection)
		err := h.Download(context.Background(), v.exec, v.dial(t), selection, hubSecret, nil)
		if !errors.Is(err, test.want) || strings.Contains(err.Error(), hubSecret) || strings.Contains(err.Error(), "signed-secret") {
			t.Errorf("%s: %v", name, err)
		}
		if len(v.created) != 0 || len(v.blobs) != 0 {
			t.Errorf("%s: something was imported", name)
		}
		if name == "other checksum" && len(v.partial) != 0 {
			t.Errorf("%s: the wrong bytes were kept", name)
		}
	}
}

func TestHubDownloadStopsWhenNothingArrives(t *testing.T) {
	s, h, v, selection := hubDownloadFixture(t, 1)
	engineShorten(t, &hubStallTimeout, 30*time.Millisecond)
	s.Intercept(func(w http.ResponseWriter, r *http.Request, download bool) bool {
		if download {
			<-r.Context().Done()
		}
		return download
	})
	err := h.Download(context.Background(), v.exec, v.dial(t), selection, hubSecret, nil)
	if !errors.Is(err, ErrDownload) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.Download(ctx, v.exec, v.dial(t), selection, hubSecret, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestHubSelectionIsSavedWhole(t *testing.T) {
	_, _, _, selection := hubDownloadFixture(t, 2)
	data, err := json.Marshal(selection)
	if err != nil || bytes.Contains(data, []byte(hubSecret)) {
		t.Fatalf("%s, %v", data, err)
	}
	var back Selection
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	// A saved model is checked again without asking Hugging Face.
	current := &Current{Selection: back, WeightsCached: true}
	s, fit, err := Default().ForModel(back).Resolve(Request{Name: "tiny", CatalogID: back.CatalogID, Quant: back.Quant, Context: 4096}, []Node{fitServer("worker-1", 16, 4)}, current)
	if err != nil || fit.Verdict != Fits || s.Digest != selection.Digest || s.Reference != selection.Reference || s.Context != 4096 {
		t.Fatalf("%+v %+v %v", s, fit, err)
	}
}
