package kvapp

import (
	"context"
	"testing"

	"github.com/karlssonsimon/lazyaz/internal/azure/keyvault"
)

func TestCloseDuringSecretReadSuppressesClipboardWrite(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		m := NewModel(nil, testConfig, nil)
		ctx, cancel := context.WithCancel(context.Background())
		m.copyCancel = cancel
		read := func(context.Context, keyvault.Vault, string, string) (string, error) {
			m.CloseTab()
			return "sensitive", nil
		}
		err := copySecretValues(ctx, read, keyvault.Vault{}, []string{"name"}, "", asJSON, func(string) error { t.Fatal("cancelled copy wrote to clipboard"); return nil })
		cancel()
		if err != context.Canceled {
			t.Fatalf("expected cancellation, got %v", err)
		}
	}
}
