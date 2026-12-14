package app

import (
	"strings"

	"github.com/karlssonsimon/lazyaz/internal/activity"
	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/azure/appconfig"
	"github.com/karlssonsimon/lazyaz/internal/azure/blob"
	"github.com/karlssonsimon/lazyaz/internal/azure/keyvault"
	"github.com/karlssonsimon/lazyaz/internal/azure/servicebus"
	"github.com/karlssonsimon/lazyaz/internal/cache"
	"github.com/karlssonsimon/lazyaz/internal/ui"

	tea "charm.land/bubbletea/v2"
)

// TabKind identifies which type of explorer a tab contains.
type TabKind int

const (
	TabBlob TabKind = iota
	TabServiceBus
	TabKeyVault
	TabDashboard
	TabAppConfig
)

func (k TabKind) String() string {
	switch k {
	case TabBlob:
		return "Blob"
	case TabServiceBus:
		return "Service Bus"
	case TabKeyVault:
		return "Key Vault"
	case TabDashboard:
		return "Dashboard"
	case TabAppConfig:
		return "App Configuration"
	default:
		return "Unknown"
	}
}

// Icon returns the glyph used in the tab bar to identify a kind, drawn
// from the supplied icon set. The icon set is config-driven — see
// ui.NewIcons — so terminal-safe Unicode (default) and Nerd Fonts both
// work via the same code path.
func (k TabKind) Icon(icons ui.Icons) string {
	switch k {
	case TabBlob:
		return icons.TabBlob
	case TabServiceBus:
		return icons.TabServiceBus
	case TabKeyVault:
		return icons.TabKeyVault
	case TabDashboard:
		return icons.TabDashboard
	case TabAppConfig:
		return icons.TabAppConfig
	}
	return "·"
}

// TabKindFromString parses a config-supplied tab kind name into a
// TabKind. Recognized values (case-insensitive): "blob", "servicebus",
// "keyvault", "dashboard", "appconfig". Returns ok=false on anything
// else so the caller can warn.
func TabKindFromString(s string) (TabKind, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "blob":
		return TabBlob, true
	case "servicebus", "service-bus", "service_bus":
		return TabServiceBus, true
	case "keyvault", "key-vault", "key_vault":
		return TabKeyVault, true
	case "dashboard":
		return TabDashboard, true
	case "appconfig", "app-config", "app_config", "appconfiguration", "app-configuration":
		return TabAppConfig, true
	default:
		return 0, false
	}
}

// Tab represents a single tab in the application.
//
// Label, when non-empty, overrides the default Kind.String() name shown
// in the tab bar. Used for connection-string / Azurite tabs whose name
// (e.g. "Azurite (local)") communicates more than the bare TabKind.
type Tab struct {
	ID    int
	Kind  TabKind
	Label string
	Model tea.Model
}

// sharedBrokers holds all shared brokers owned by the parent.
// Each broker manages both the cache store and the in-flight fetch
// coordination, so tabs that request the same data share a single
// API call.
type sharedBrokers struct {
	subscriptions *cache.Broker[azure.Subscription]

	blobAccounts   *cache.Broker[blob.Account]
	blobContainers *cache.Broker[blob.ContainerInfo]
	blobs          *cache.Broker[blob.BlobEntry]

	sbNamespaces *cache.Broker[servicebus.Namespace]
	sbEntities   *cache.Broker[servicebus.Entity]
	sbTopicSubs  *cache.Broker[servicebus.TopicSubscription]

	kvVaults       *cache.Broker[keyvault.Vault]
	kvSecrets      *cache.Broker[keyvault.Secret]
	kvVersions     *cache.Broker[keyvault.SecretVersion]
	kvCerts        *cache.Broker[keyvault.Certificate]
	kvCertVersions *cache.Broker[keyvault.CertificateVersion]
	kvKeys         *cache.Broker[keyvault.Key]
	kvKeyVersions  *cache.Broker[keyvault.KeyVersion]

	acStores   *cache.Broker[appconfig.Store]
	acSettings *cache.Broker[appconfig.Setting]
}

// bindRegistry wires r into every broker so activity tracking is
// automatic. Called once at app startup.
func (b *sharedBrokers) bindRegistry(r *activity.Registry) {
	b.subscriptions.SetRegistry(r, "Subscriptions")
	b.blobAccounts.SetRegistry(r, "Storage accounts")
	b.blobContainers.SetRegistry(r, "Containers")
	b.blobs.SetRegistry(r, "Blobs")
	b.sbNamespaces.SetRegistry(r, "Service Bus namespaces")
	b.sbEntities.SetRegistry(r, "Queues and topics")
	b.sbTopicSubs.SetRegistry(r, "Topic subscriptions")
	b.kvVaults.SetRegistry(r, "Key vaults")
	b.kvSecrets.SetRegistry(r, "Secrets")
	b.kvVersions.SetRegistry(r, "Secret versions")
	b.kvCerts.SetRegistry(r, "Certificates")
	b.kvCertVersions.SetRegistry(r, "Certificate versions")
	b.kvKeys.SetRegistry(r, "Keys")
	b.kvKeyVersions.SetRegistry(r, "Key versions")
	b.acStores.SetRegistry(r, "Configuration stores")
	b.acSettings.SetRegistry(r, "Settings")
}

// resetAll cancels all active streams and clears all cached data.
// Called after az login to invalidate stale tenant-scoped data.
func (b *sharedBrokers) resetAll() {
	b.subscriptions.Reset()
	b.blobAccounts.Reset()
	b.blobContainers.Reset()
	b.blobs.Reset()
	b.sbNamespaces.Reset()
	b.sbEntities.Reset()
	b.sbTopicSubs.Reset()
	b.kvVaults.Reset()
	b.kvSecrets.Reset()
	b.kvVersions.Reset()
	b.kvCerts.Reset()
	b.kvCertVersions.Reset()
	b.kvKeys.Reset()
	b.kvKeyVersions.Reset()
	b.acStores.Reset()
	b.acSettings.Reset()
}

func sharedBroker[T any](db *cache.DB, table string, key func(T) string) *cache.Broker[T] {
	if db == nil {
		return cache.NewBroker(cache.NewMap[T](), key)
	}
	return cache.NewBroker(cache.NewStore[T](db, table), key)
}

func newSharedBrokers(db *cache.DB) sharedBrokers {
	return sharedBrokers{
		subscriptions: sharedBroker(db, "subscriptions", azure.SubscriptionKey),

		blobAccounts:   sharedBroker(db, "blob_accounts", blob.AccountKey),
		blobContainers: sharedBroker(db, "blob_containers", blob.ContainerKey),
		blobs:          sharedBroker(db, "blobs", blob.BlobEntryKey),

		sbNamespaces: sharedBroker(db, "sb_namespaces", servicebus.NamespaceKey),
		sbEntities:   sharedBroker(db, "sb_entities", servicebus.EntityKey),
		sbTopicSubs:  sharedBroker(db, "sb_topic_subs", servicebus.TopicSubscriptionKey),

		kvVaults:       sharedBroker(db, "kv_vaults", keyvault.VaultKey),
		kvSecrets:      sharedBroker(db, "kv_secrets", keyvault.SecretKey),
		kvVersions:     sharedBroker(db, "kv_secret_versions", keyvault.VersionKey),
		kvCerts:        sharedBroker(db, "kv_certs", keyvault.CertificateKey),
		kvCertVersions: sharedBroker(db, "kv_cert_versions", keyvault.CertificateVersionKey),
		kvKeys:         sharedBroker(db, "kv_keys", keyvault.KvKeyKey),
		kvKeyVersions:  sharedBroker(db, "kv_key_versions", keyvault.KeyVersionKey),

		acStores:   sharedBroker(db, "ac_stores", appconfig.StoreKey),
		acSettings: sharedBroker(db, "ac_settings", appconfig.SettingKey),
	}
}
