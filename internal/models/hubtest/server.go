package hubtest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Repo is one repository. Commits maps a commit to its files.
type Repo struct {
	Head    string // the commit of main
	Commits map[string]map[string][]byte
	Gated   string // auto or manual
	Private bool
	License string
	Base    string   // base_model
	Small   []string // names of files stored outside LFS
}

type Request struct {
	Host, Method, Path, Authorization, Range string
}

// Server answers like the Hub: the listing on one host, the bytes on another.
type Server struct {
	Hub, Downloads *url.URL

	mu          sync.Mutex
	repos       map[string]*Repo
	renamed     map[string]string
	tokens      map[string][]string // the private and gated repositories a token can read
	requests    []Request
	conversions map[string][]map[string]any
	intercept   func(w http.ResponseWriter, r *http.Request, download bool) bool
}

func SHA(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// Commit is a valid commit name made of one letter.
func Commit(letter string) string { return strings.Repeat(letter, 40) }

func New(t testing.TB) *Server {
	s := &Server{repos: map[string]*Repo{}, renamed: map[string]string{}, tokens: map[string][]string{}, conversions: map[string][]map[string]any{}}
	hub, downloads := httptest.NewServer(http.HandlerFunc(s.hub)), httptest.NewServer(http.HandlerFunc(s.download))
	t.Cleanup(hub.Close)
	t.Cleanup(downloads.Close)
	s.Hub, _ = url.Parse(hub.URL)
	s.Downloads, _ = url.Parse(downloads.URL)
	return s
}

func (s *Server) Put(name string, repo Repo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repos[name] = &repo
}

func (s *Server) Remove(name string) { s.mu.Lock(); defer s.mu.Unlock(); delete(s.repos, name) }

func (s *Server) Rename(from, to string) { s.mu.Lock(); defer s.mu.Unlock(); s.renamed[from] = to }

// Token makes a token valid, with access to these private or gated repositories.
func (s *Server) Token(token string, repositories ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[token] = repositories
}

func (s *Server) Revoke(token string) { s.mu.Lock(); defer s.mu.Unlock(); delete(s.tokens, token) }

func (s *Server) Conversion(of, name string, downloads int, gated any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conversions[of] = append(s.conversions[of], map[string]any{"id": name, "downloads": downloads, "gated": gated})
}

// Intercept may answer a request itself and then returns true.
func (s *Server) Intercept(f func(w http.ResponseWriter, r *http.Request, download bool) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.intercept = f
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Server) record(w http.ResponseWriter, r *http.Request, download bool) bool {
	s.mu.Lock()
	s.requests = append(s.requests, Request{r.Host, r.Method, r.URL.EscapedPath(), r.Header.Get("Authorization"), r.Header.Get("Range")})
	intercept := s.intercept
	s.mu.Unlock()
	return intercept != nil && intercept(w, r, download)
}

func refuse(w http.ResponseWriter, status int, code, message string) {
	if code != "" {
		w.Header().Set("X-Error-Code", code)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (s *Server) hub(w http.ResponseWriter, r *http.Request) {
	if s.record(w, r, false) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	access, valid := s.tokens[token]
	path := r.URL.EscapedPath()
	if path == "/api/whoami-v2" {
		if !valid {
			refuse(w, 401, "", "Invalid user token.")
			return
		}
		_, _ = w.Write([]byte(`{"name":"someone"}`))
		return
	}
	if path == "/api/models" {
		for _, filter := range r.URL.Query()["filter"] {
			if of, ok := strings.CutPrefix(filter, "base_model:quantized:"); ok {
				_ = json.NewEncoder(w).Encode(append([]map[string]any{}, s.conversions[of]...))
				return
			}
		}
	}
	var name, revision, file string
	listing := false
	if rest, ok := strings.CutPrefix(path, "/api/models/"); ok {
		name, revision, _ = strings.Cut(rest, "/revision/")
		listing = true
	} else {
		var rest string
		name, rest, _ = strings.Cut(strings.TrimPrefix(path, "/"), "/resolve/")
		revision, file, _ = strings.Cut(rest, "/")
	}
	revision, _ = url.PathUnescape(revision)
	file, _ = url.PathUnescape(file)
	if to := s.renamed[name]; to != "" {
		w.Header().Set("Location", strings.Replace(path, name, to, 1)+"?"+r.URL.RawQuery)
		w.WriteHeader(307)
		return
	}
	repo := s.repos[name]
	allowed := slices.Contains(access, name)
	if repo == nil || repo.Private && !allowed {
		if valid {
			refuse(w, 404, "RepoNotFound", "Repository not found")
		} else {
			refuse(w, 401, "", "Invalid username or password.")
		}
		return
	}
	if revision == "main" {
		revision = repo.Head
	}
	files, ok := repo.Commits[revision]
	if !ok {
		refuse(w, 404, "RevisionNotFound", "Invalid rev id")
		return
	}
	if listing {
		s.list(w, name, revision, repo, files)
		return
	}
	data, ok := files[file]
	if !ok {
		refuse(w, 404, "EntryNotFound", "Entry not found")
		return
	}
	if repo.Gated != "" && !allowed {
		status := 401
		if valid {
			status = 403
		}
		refuse(w, status, "GatedRepo", "Access to model is restricted.")
		return
	}
	w.Header().Set("X-Repo-Commit", revision)
	w.Header().Set("X-Linked-Etag", `"`+SHA(data)+`"`)
	w.Header().Set("X-Linked-Size", itoa(len(data)))
	w.Header().Set("Location", s.Downloads.String()+"/store/"+SHA(data)+"?Signature=signed-secret")
	w.WriteHeader(302)
}

func itoa(n int) string { data, _ := json.Marshal(n); return string(data) }

func (s *Server) list(w http.ResponseWriter, name, commit string, repo *Repo, files map[string][]byte) {
	var gated any = false
	if repo.Gated != "" {
		gated = repo.Gated
	}
	siblings, names := []map[string]any{}, []string{}
	for file := range files {
		names = append(names, file)
	}
	slices.Sort(names)
	for _, file := range names {
		item := map[string]any{"rfilename": file, "size": len(files[file])}
		if !slices.Contains(repo.Small, file) {
			item["lfs"] = map[string]any{"sha256": SHA(files[file]), "size": len(files[file]), "pointerSize": 130}
		}
		siblings = append(siblings, item)
	}
	tags := []string{"gguf"}
	if repo.License != "" {
		tags = append(tags, "license:"+repo.License)
	}
	if repo.Base != "" {
		tags = append(tags, "base_model:"+repo.Base, "base_model:quantized:"+repo.Base)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": name, "sha": commit, "private": repo.Private, "gated": gated, "tags": tags, "downloads": 1234, "siblings": siblings,
		"cardData": map[string]any{"license": repo.License},
	})
}

func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	if s.record(w, r, true) {
		return
	}
	if r.URL.Query().Get("Signature") != "signed-secret" {
		w.WriteHeader(403)
		return
	}
	sum := strings.TrimPrefix(r.URL.Path, "/store/")
	s.mu.Lock()
	var data []byte
	for _, repo := range s.repos {
		for _, files := range repo.Commits {
			for _, file := range files {
				if SHA(file) == sum {
					data = file
				}
			}
		}
	}
	s.mu.Unlock()
	if data == nil {
		w.WriteHeader(404)
		return
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}
