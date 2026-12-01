package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeSource struct {
	latest    string
	latestErr error
	applyErr  error
	lookups   int
	applied   []string
}

func (f *fakeSource) Latest(context.Context) (string, error) {
	f.lookups++
	return f.latest, f.latestErr
}

func (f *fakeSource) Apply(_ context.Context, tag string) error {
	f.applied = append(f.applied, tag)
	return f.applyErr
}

func TestRunUpdateRefusesBuildsWithoutAVersion(t *testing.T) {
	for _, version := range []string{"dev", "0.35.1-next"} {
		src := &fakeSource{latest: "v0.36.0"}
		var out bytes.Buffer
		err := runUpdate(context.Background(), src, version, &out)
		want := "this build (" + version + ") cannot update itself"
		if err == nil || err.Error() != want {
			t.Fatalf("version %s: err = %v, want %q", version, err, want)
		}
		if src.lookups != 0 || len(src.applied) != 0 {
			t.Fatalf("version %s: contacted the release source", version)
		}
	}
}

func TestRunUpdateAlreadyCurrent(t *testing.T) {
	for _, latest := range []string{"v0.35.0", "v0.34.0"} {
		src := &fakeSource{latest: latest}
		var out bytes.Buffer
		if err := runUpdate(context.Background(), src, "0.35.0", &out); err != nil {
			t.Fatalf("latest %s: %v", latest, err)
		}
		if got := strings.TrimSpace(out.String()); got != "lazyaz 0.35.0 is up to date" {
			t.Fatalf("latest %s: output = %q, want %q", latest, got, "lazyaz 0.35.0 is up to date")
		}
		if len(src.applied) != 0 {
			t.Fatalf("latest %s: applied %v, want nothing", latest, src.applied)
		}
	}
}

func TestRunUpdateInstallsNewer(t *testing.T) {
	src := &fakeSource{latest: "v0.36.0"}
	var out bytes.Buffer
	if err := runUpdate(context.Background(), src, "0.35.0", &out); err != nil {
		t.Fatal(err)
	}
	if len(src.applied) != 1 || src.applied[0] != "v0.36.0" {
		t.Fatalf("applied = %v, want [v0.36.0]", src.applied)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if last := lines[len(lines)-1]; last != "updated lazyaz 0.35.0 to v0.36.0" {
		t.Fatalf("last line = %q, want %q", last, "updated lazyaz 0.35.0 to v0.36.0")
	}
}

func TestRunUpdateReportsFailures(t *testing.T) {
	lookup := &fakeSource{latestErr: errors.New("no route to host")}
	var out bytes.Buffer
	if err := runUpdate(context.Background(), lookup, "0.35.0", &out); err == nil {
		t.Fatal("lookup failure was not returned")
	}
	if len(lookup.applied) != 0 {
		t.Fatal("applied an update after the lookup failed")
	}

	apply := &fakeSource{latest: "v0.36.0", applyErr: errors.New("checksum mismatch")}
	out.Reset()
	err := runUpdate(context.Background(), apply, "0.35.0", &out)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want the apply failure", err)
	}
	if strings.Contains(out.String(), "updated") || strings.Contains(out.String(), "up to date") {
		t.Fatalf("output = %q claims success after a failure", out.String())
	}
}
