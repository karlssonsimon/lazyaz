package blob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
)

// These tests talk to a real Azurite, because the conditions they check
// are enforced by the storage service and a fake would only repeat what
// the test expects. They run when LAZYAZ_AZURITE_ENDPOINT names a blob
// endpoint; compose.yaml at the repository root starts one:
//
//	podman compose up -d
//	LAZYAZ_AZURITE_ENDPOINT=http://127.0.0.1:10100/devstoreaccount1 go test ./internal/azure/blob/
//	podman compose down
const azuriteEndpointEnv = "LAZYAZ_AZURITE_ENDPOINT"

type azuriteContainer struct {
	t       *testing.T
	svc     *Service
	account Account
	name    string
}

// newAzuriteContainer gives each test its own container, so tests don't
// see each other's blobs and an emulator shared with other work stays
// clean.
func newAzuriteContainer(t *testing.T) azuriteContainer {
	t.Helper()
	endpoint := os.Getenv(azuriteEndpointEnv)
	if endpoint == "" {
		t.Skip(azuriteEndpointEnv + " is not set")
	}
	account, err := AccountFromConnectionString(AzuriteConnectionString + "BlobEndpoint=" + endpoint + ";")
	if err != nil {
		t.Fatal(err)
	}
	c := azuriteContainer{
		t:       t,
		svc:     NewService(nil),
		account: account,
		name:    fmt.Sprintf("lazyaz-test-%d", time.Now().UnixNano()),
	}
	if err := c.svc.CreateContainer(t.Context(), account, c.name); err != nil {
		t.Fatalf("create container on %s: %v", endpoint, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.svc.DeleteContainer(ctx, account, c.name); err != nil {
			t.Errorf("delete container %s: %v", c.name, err)
		}
	})
	return c
}

func (c azuriteContainer) upload(blobName, content, etag string) error {
	c.t.Helper()
	path := filepath.Join(c.t.TempDir(), "upload")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
	return c.svc.UploadBlob(c.t.Context(), c.account, c.name, blobName, path, etag, nil)
}

func (c azuriteContainer) etag(blobName string) string {
	c.t.Helper()
	existing, err := c.svc.ExistingBlobs(c.t.Context(), c.account, c.name, []string{blobName})
	if err != nil {
		c.t.Fatal(err)
	}
	return existing[blobName]
}

func (c azuriteContainer) content(blobName string) string {
	c.t.Helper()
	data, err := c.svc.ReadBlobRange(c.t.Context(), c.account, c.name, blobName, 0, 1024)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(data)
}

func TestAzuriteUploadRefusesToOverwriteUnseenChanges(t *testing.T) {
	c := newAzuriteContainer(t)

	if got := c.etag("report.txt"); got != "" {
		t.Fatalf("blob exists before upload, etag %q", got)
	}
	if err := c.upload("report.txt", "first", ""); err != nil {
		t.Fatalf("create: %v", err)
	}

	// The blob appeared after the conflict check found nothing.
	err := c.upload("report.txt", "clobber", "")
	if !bloberror.HasCode(err, bloberror.BlobAlreadyExists) {
		t.Fatalf("create over an existing blob: %v", err)
	}

	seen := c.etag("report.txt")
	if seen == "" {
		t.Fatal("no etag for an existing blob")
	}
	if err := c.upload("report.txt", "second", seen); err != nil {
		t.Fatalf("overwrite the version that was seen: %v", err)
	}

	// Someone else wrote "second" after the user confirmed over "first".
	err = c.upload("report.txt", "clobber", seen)
	if !bloberror.HasCode(err, bloberror.ConditionNotMet) {
		t.Fatalf("overwrite a version that was never seen: %v", err)
	}
	if got := c.content("report.txt"); got != "second" {
		t.Fatalf("blob holds %q, want second", got)
	}
}

func TestAzuriteDownloadKeepsLocalFilesOnFailure(t *testing.T) {
	c := newAzuriteContainer(t)
	if err := c.upload("logs/app.log", "from azure", ""); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.log", "gone.log"} {
		if err := os.WriteFile(filepath.Join(root, "logs", name), []byte("local"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	downloaded := 0
	results, err := c.svc.DownloadBlobs(t.Context(), c.account, c.name, []string{"logs/app.log", "logs/gone.log"}, root, func() { downloaded++ })
	if err != nil || len(results) != 2 {
		t.Fatalf("download: %v, %+v", err, results)
	}
	if results[0].Err != nil || results[0].Destination != filepath.Join(root, "logs", "app.log") {
		t.Fatalf("existing blob: %+v", results[0])
	}
	if !bloberror.HasCode(results[1].Err, bloberror.BlobNotFound) {
		t.Fatalf("missing blob: %v", results[1].Err)
	}

	for name, want := range map[string]string{"app.log": "from azure", "gone.log": "local"} {
		data, err := os.ReadFile(filepath.Join(root, "logs", name))
		if err != nil || !bytes.Equal(data, []byte(want)) {
			t.Fatalf("%s holds %q, %v; want %q", name, data, err, want)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "logs"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("leftover files: %v, %v", entries, err)
	}
}

func TestAzuriteDownloadStopsWhenCancelled(t *testing.T) {
	c := newAzuriteContainer(t)
	if err := c.upload("a.txt", "from azure", ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root := t.TempDir()
	results, err := c.svc.DownloadBlobs(ctx, c.account, c.name, []string{"a.txt"}, root, func() {})
	if !errors.Is(err, context.Canceled) || len(results) != 0 {
		t.Fatalf("got %+v, %v", results, err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("cancelled download wrote %v", entries)
	}
}
