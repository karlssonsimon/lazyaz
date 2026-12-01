package appconfig

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azappconfig"
)

// captureTransport records the last request and answers with a stored
// key-value so the SDK's response handling is satisfied.
type captureTransport struct {
	method string
	body   []byte
	hash   string
	auth   string
}

func (c *captureTransport) Do(req *http.Request) (*http.Response, error) {
	c.method = req.Method
	c.hash = req.Header.Get("x-ms-content-sha256")
	c.auth = req.Header.Get("Authorization")
	c.body = nil
	if req.Body != nil {
		c.body, _ = io.ReadAll(req.Body)
	}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/vnd.microsoft.appconfig.kv+json"}, "Sync-Token": []string{"id=1;sn=1"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(`{"key":"k","value":"v"}`))),
		Request:    req,
	}
	return resp, nil
}

func keyClient(t *testing.T, tr *captureTransport) *azappconfig.Client {
	t.Helper()
	opts := clientOptions()
	opts.Transport = tr
	secret := base64.StdEncoding.EncodeToString([]byte("not-a-real-secret"))
	c, err := azappconfig.NewClientFromConnectionString("Endpoint=https://store.azconfig.io;Id=abc;Secret="+secret, opts)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func bodyTags(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("body is not JSON: %q", body)
	}
	tags, _ := doc["tags"].(map[string]any)
	return tags
}

// A write that carries tags sends them, and the access-key signature
// covers the body as sent: the policy ran before signing.
func TestWriteCarriesTagsAndIsSignedAfterwards(t *testing.T) {
	tr := &captureTransport{}
	c := keyClient(t, tr)
	value := "v"
	ctx := withTags(context.Background(), map[string]string{"owner": "team-a", "env": "prod"})
	if _, err := c.SetSetting(ctx, "k", &value, nil); err != nil {
		t.Fatal(err)
	}
	if tr.method != http.MethodPut {
		t.Fatalf("method = %s", tr.method)
	}
	tags := bodyTags(t, tr.body)
	if tags["owner"] != "team-a" || tags["env"] != "prod" {
		t.Fatalf("tags not in the request body: %s", tr.body)
	}
	var doc map[string]any
	_ = json.Unmarshal(tr.body, &doc)
	if doc["value"] != "v" {
		t.Fatalf("value lost while adding tags: %s", tr.body)
	}
	sum := sha256.Sum256(tr.body)
	if want := base64.StdEncoding.EncodeToString(sum[:]); tr.hash != want {
		t.Fatalf("signed body hash %q does not match the body sent (%q): tags were added after signing", tr.hash, want)
	}
	if tr.auth == "" {
		t.Fatal("request was not signed")
	}
}

// Without tags the body is left exactly as the SDK built it.
func TestWriteWithoutTagsIsUntouched(t *testing.T) {
	tr := &captureTransport{}
	c := keyClient(t, tr)
	value := "v"
	if _, err := c.SetSetting(context.Background(), "k", &value, nil); err != nil {
		t.Fatal(err)
	}
	if tags := bodyTags(t, tr.body); len(tags) != 0 {
		t.Fatalf("tags appeared from nowhere: %s", tr.body)
	}
	if withTags(context.Background(), nil) != context.Background() {
		t.Fatal("empty tags should not mark the context")
	}
}

// The Service methods pass tags through: an edit keeps the setting's
// own, a create sends the ones given.
func TestServiceWritesPreserveTags(t *testing.T) {
	tr := &captureTransport{}
	svc := NewService(nil)
	store := Store{Name: "store", Endpoint: "https://store.azconfig.io"}
	svc.clients[store.Endpoint] = keyClient(t, tr) // stand in for the AAD client

	existing := Setting{Key: "k", Label: "prod", Value: "old", Tags: map[string]string{"owner": "team-a"}, ETag: `"e"`}
	if _, err := svc.SetValue(context.Background(), store, existing, "new"); err != nil {
		t.Fatal(err)
	}
	if tags := bodyTags(t, tr.body); tags["owner"] != "team-a" {
		t.Fatalf("SetValue dropped the setting's tags: %s", tr.body)
	}

	if _, err := svc.AddSetting(context.Background(), store, "k2", "", "v", "", map[string]string{"copied": "yes"}); err != nil {
		t.Fatal(err)
	}
	if tags := bodyTags(t, tr.body); tags["copied"] != "yes" {
		t.Fatalf("AddSetting did not send tags: %s", tr.body)
	}
}
