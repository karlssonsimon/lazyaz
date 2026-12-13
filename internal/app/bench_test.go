package app

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/cache"
	"github.com/karlssonsimon/lazyaz/internal/keymap"
	"github.com/karlssonsimon/lazyaz/internal/ui"
)

// Measure local setup separately from Azure discovery and network latency.
func BenchmarkStartup(b *testing.B) {
	cfg, km := testConfig(), keymap.Default()
	path := filepath.Join(b.TempDir(), "cache.db")
	for _, warm := range []bool{false, true} {
		name := "Empty"
		if warm {
			name = "Cached"
		}
		b.Run(name, func(b *testing.B) {
			if warm {
				db, err := cache.OpenDB(path)
				if err != nil {
					b.Fatal(err)
				}
				seedSubscriptions(db)
				db.SetPreference(lastSubscriptionPrefKey, "sub-42")
				if err := db.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				db, err := cache.OpenDB(path)
				if err != nil {
					b.Fatal(err)
				}
				m := NewModel(nil, nil, nil, nil, cfg, db, km)
				if len(m.tabs) != 1 {
					b.Fatal("expected dashboard")
				}
				if err := db.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func seedSubscriptions(db *cache.DB) {
	subs := make([]azure.Subscription, 100)
	for i := range subs {
		subs[i] = azure.Subscription{ID: fmt.Sprintf("sub-%d", i), Name: fmt.Sprintf("Environment %d", i)}
	}
	newSharedBrokers(db).subscriptions.Set("", subs)
}

func BenchmarkSwitchTabAndRender(b *testing.B) {
	db, err := cache.OpenDB(filepath.Join(b.TempDir(), "cache.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	seedSubscriptions(db)
	cfg := testConfig()
	for i, kind := range []string{"blob", "servicebus", "keyvault", "appconfig", "dashboard"} {
		cfg.Tabs = append(cfg.Tabs, ui.TabConfig{Kind: kind, Subscription: fmt.Sprintf("sub-%d", i)})
	}
	m := NewModel(nil, nil, nil, nil, cfg, db, keymap.Default())
	m.width, m.height = 140, 40
	b.ReportAllocs()
	for b.Loop() {
		next, _ := m.Update(nextTabMsg{})
		m = next.(Model)
		_ = m.View()
	}
}
