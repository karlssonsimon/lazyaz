package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		current, latest string
		want            bool
	}{
		{"0.35.0", "v0.36.0", true},
		{"0.35.0", "v0.35.0", false},
		{"0.36.0", "v0.35.9", false},
		{"0.9.0", "v0.10.0", true},
		{"1.0.0", "v0.99.99", false},
		{"dev", "v0.36.0", false},
		{"0.35.0", "garbage", false},
		{"0.35.0-next", "v0.36.0", false},
		{"", "v0.36.0", false},
	}
	for _, tc := range cases {
		if got := Newer(tc.current, tc.latest); got != tc.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", tc.current, tc.latest, got, tc.want)
		}
	}
}

func TestValid(t *testing.T) {
	valid := []string{"1.2.3", "v1.2.3", "v0.36.0", "10.20.30"}
	for _, v := range valid {
		if !Valid(v) {
			t.Errorf("Valid(%q) = false, want true", v)
		}
	}
	invalid := []string{"", "dev", "v1.2", "1.2.3.4", "v1.2.x", "1.2.3-next", "../evil", "v-1.2.3", "v1.2.3/..", "vv1.2.3", "1..3", "+1.2.3"}
	for _, v := range invalid {
		if Valid(v) {
			t.Errorf("Valid(%q) = true, want false", v)
		}
	}
}

const latestPath = "/karlssonsimon/lazyaz/releases/latest"

func TestLatestReadsTagFromRedirect(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == latestPath {
			http.Redirect(w, r, "/karlssonsimon/lazyaz/releases/tag/v0.36.0", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tag, err := Source{BaseURL: srv.URL}.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if tag != "v0.36.0" {
		t.Fatalf("tag = %q, want v0.36.0", tag)
	}
	if len(paths) != 1 || paths[0] != latestPath {
		t.Fatalf("requests = %v, want only %s", paths, latestPath)
	}
}

func TestLatestRejectsUnexpectedAnswers(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"no releases": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/karlssonsimon/lazyaz/releases", http.StatusFound)
		},
		"ok without redirect": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		},
		"server error": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
		"tag is not a version": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/karlssonsimon/lazyaz/releases/tag/../evil")
			w.WriteHeader(http.StatusFound)
		},
		"redirect without location": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusFound)
		},
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(handler)
			defer srv.Close()
			tag, err := Source{BaseURL: srv.URL}.Latest(context.Background())
			if err == nil {
				t.Fatalf("Latest = %q, want an error", tag)
			}
		})
	}
}

func TestLatestHonorsContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/karlssonsimon/lazyaz/releases/tag/v0.36.0", http.StatusFound)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Source{BaseURL: srv.URL}).Latest(ctx); err == nil {
		t.Fatal("Latest with a cancelled context succeeded, want an error")
	}
}
