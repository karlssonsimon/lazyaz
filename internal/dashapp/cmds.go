package dashapp

import (
	"context"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/cache"

	tea "charm.land/bubbletea/v2"
)

// namespacesLoadedMsg carries the result of a namespaces fetch for the
// active subscription. done=false indicates a streamed intermediate page.
type namespacesLoadedMsg struct {
	refreshID  uint64
	namespaces []servicebus.Namespace
	done       bool
	err        error
	next       tea.Cmd
}

// entitiesLoadedMsg carries entities for a single namespace, as part of
// the per-namespace fan-out.
type entitiesLoadedMsg struct {
	refreshID uint64
	namespace servicebus.Namespace
	entities  []servicebus.Entity
	done      bool
	err       error
	next      tea.Cmd
}

func fetchNamespacesCmd(refreshID uint64, svc *servicebus.Service, broker *cache.Broker[servicebus.Namespace], subscriptionID string, seed []servicebus.Namespace) tea.Cmd {
	cmd, _ := broker.Subscribe(subscriptionID, seed, func(ctx context.Context, send func([]servicebus.Namespace)) error {
		return svc.ListNamespaces(ctx, subscriptionID, send)
	}, func(p cache.Page[servicebus.Namespace]) tea.Msg {
		return namespacesLoadedMsg{refreshID: refreshID, namespaces: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

func fetchEntitiesCmd(refreshID uint64, svc *servicebus.Service, broker *cache.Broker[servicebus.Entity], subscriptionID string, ns servicebus.Namespace) tea.Cmd {
	cacheKey := cache.Key(subscriptionID, ns.Name)
	cmd, _ := broker.Subscribe(cacheKey, nil, func(ctx context.Context, send func([]servicebus.Entity)) error {
		return svc.ListEntities(ctx, ns, send)
	}, func(p cache.Page[servicebus.Entity]) tea.Msg {
		return entitiesLoadedMsg{refreshID: refreshID, namespace: ns, entities: p.Items, done: p.Done, err: p.Err, next: p.Next}
	})
	return cmd
}

// metricsLoadedMsg carries Azure Monitor metric counts for all entities
// in one namespace. Used on tick-based refresh to update counts without
// re-listing entity structure.
type metricsLoadedMsg struct {
	refreshID uint64
	namespace servicebus.Namespace
	counts    []servicebus.EntityCounts
	err       error
}

func fetchMetricsCmd(refreshID uint64, svc *servicebus.Service, ns servicebus.Namespace) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		counts, err := svc.GetNamespaceMetrics(ctx, ns)
		return metricsLoadedMsg{refreshID: refreshID, namespace: ns, counts: counts, err: err}
	}
}
