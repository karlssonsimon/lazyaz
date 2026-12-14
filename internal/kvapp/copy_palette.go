package kvapp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/appshell"
	"github.com/karlssonsimon/lazyaz/internal/azure/keyvault"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

// copyTargets builds the copy palette entries for the current scope.
// Values are identifiers only — secret/key material stays behind the
// explicit yank flows so the palette can't leak it by accident.
func (m Model) copyTargets() []ui.CopyTarget {
	var targets []ui.CopyTarget

	switch item := m.secretsList.SelectedItem().(type) {
	case secretItem:
		targets = append(targets, ui.CopyTarget{Label: "Secret name", Value: item.secret.Name})
	case certItem:
		targets = append(targets, ui.CopyTarget{Label: "Certificate name", Value: item.cert.Name})
	case keyItem:
		targets = append(targets, ui.CopyTarget{Label: "Key name", Value: item.key.Name})
	}
	if m.focus == versionsPane {
		if item, ok := m.versionsList.SelectedItem().(versionItem); ok {
			targets = append(targets, ui.CopyTarget{Label: "Version", Value: item.version.Version})
		}
	}
	if m.hasVault {
		targets = append(targets, ui.CopyTarget{Label: "Vault", Value: m.currentVault.Name})
		if m.currentVault.VaultURI != "" {
			targets = append(targets, ui.CopyTarget{Label: "Vault URI", Value: m.currentVault.VaultURI})
		}
	}
	return targets
}

// openCopyPalette opens the palette, or explains why there's nothing
// to copy yet.
func (m Model) openCopyPalette() (Model, tea.Cmd) {
	targets := m.copyTargets()
	if len(targets) == 0 {
		m.Notify(appshell.LevelInfo, "Nothing to copy here yet")
		return m, nil
	}
	m.copyOverlay.Open(targets)
	return m, nil
}

// copyToClipboard copies text to the system clipboard.
func (m Model) copyToClipboard(text string) (Model, tea.Cmd) {
	m.cancelCopy()
	return m, func() tea.Msg {
		if err := ui.WriteClipboard(text); err != nil {
			return clipboardMsg{err: err}
		}
		return clipboardMsg{text: text}
	}
}

// Keep plaintext inside the command. Only status returns to the UI.
type secretsCopiedMsg struct {
	spinnerID int
	count     int
	err       error
}

func (m *Model) cancelCopy() {
	if m.copyCancel != nil {
		m.copyCancel()
		m.copyCancel = nil
		if m.LoadingSpinnerID == m.copySpinnerID {
			m.ClearLoading()
			m.DismissSpinner(m.copySpinnerID)
		}
	}
}

func (m Model) CloseTab() {
	m.clearReveals()
}

func (m Model) copySecrets(names []string, version string, asJSON bool) (Model, tea.Cmd) {
	m.cancelCopy()
	timeout := 30 * time.Second
	if asJSON {
		timeout = time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	m.copyCancel = cancel
	spinnerID := m.LoadingSpinnerID
	m.copySpinnerID = spinnerID
	svc, vault := m.service, m.currentVault
	cmd := func() tea.Msg {
		defer cancel()
		err := copySecretValues(ctx, svc.GetSecretValue, vault, names, version, asJSON, ui.WriteClipboard)
		return secretsCopiedMsg{spinnerID: spinnerID, count: len(names), err: err}
	}
	return m, tea.Batch(m.Spinner.Tick, cmd)
}

func copySecretValues(ctx context.Context, read func(context.Context, keyvault.Vault, string, string) (string, error), vault keyvault.Vault, names []string, version string, asJSON bool, write func(string) error) error {
	var text string
	if asJSON {
		values := make(map[string]string, len(names))
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			value, err := read(ctx, vault, name, "")
			if err != nil {
				return err
			}
			values[name] = value
		}
		data, err := json.MarshalIndent(values, "", "  ")
		if err != nil {
			return err
		}
		defer clear(data)
		text = string(data)
	} else {
		value, err := read(ctx, vault, names[0], version)
		if err != nil {
			return err
		}
		text = value
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return write(text)
}
