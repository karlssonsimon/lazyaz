package servicebus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/karlssonsimon/lazyaz/internal/azure"
	"github.com/karlssonsimon/lazyaz/internal/safego"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"github.com/Azure/azure-sdk-for-go/sdk/monitor/azquery"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/servicebus/armservicebus"
)

const maxBodyPreview = 512

var lockedMessageSessionCounter uint64

type EntityKind int

const (
	EntityQueue EntityKind = iota
	EntityTopic
)

type Namespace struct {
	Name           string
	SubscriptionID string
	ResourceGroup  string
	FQDN           string
}

type Entity struct {
	Name            string
	Kind            EntityKind
	ActiveMsgCount  int64
	DeadLetterCount int64
	// RequiresSession means the broker refuses plain receivers on the
	// active queue; peeks go through sessions. The DLQ is never
	// session-aware. Always false for topics (it lives on the
	// subscription).
	RequiresSession bool
}

type TopicSubscription struct {
	Name            string
	ActiveMsgCount  int64
	DeadLetterCount int64
	RequiresSession bool
}

// Key functions for cache deduplication.
func NamespaceKey(ns Namespace) string                { return ns.Name }
func EntityKey(e Entity) string                       { return e.Name }
func TopicSubscriptionKey(s TopicSubscription) string { return s.Name }

type PeekedMessage struct {
	MessageID      string
	LockID         string
	SequenceNumber int64
	DeliveryCount  uint32
	EnqueuedAt     time.Time
	BodyPreview    string
	FullBody       string

	// Broker metadata for debugging and fault inspection. The
	// DeadLetter* fields are set by the broker when a message is
	// dead-lettered; AppProperties are the sender's custom headers
	// with values stringified for display.
	ContentType           string
	CorrelationID         string
	Subject               string
	SessionID             string
	DeadLetterReason      string
	DeadLetterDescription string
	DeadLetterSource      string
	AppProperties         map[string]string

	// The remaining broker properties, shown in the message view's
	// broker-properties table. Zero values mean the broker did not
	// set them; the table renders those as dashes.
	EnqueuedSequenceNumber int64
	ExpiresAt              time.Time
	LockedUntil            time.Time
	LockToken              string
	PartitionKey           string
	ReplyTo                string
	ReplyToSessionID       string
	ScheduledEnqueueTime   time.Time
	TimeToLive             time.Duration
	To                     string
	State                  string
}

// peekedFromReceived converts an SDK message into the display type,
// dereferencing the SDK's optional pointers.
func peekedFromReceived(msg *azservicebus.ReceivedMessage) PeekedMessage {
	entry := PeekedMessage{
		MessageID:     msg.MessageID,
		DeliveryCount: msg.DeliveryCount,
		FullBody:      string(msg.Body),
		BodyPreview:   truncateBody(msg.Body, maxBodyPreview),
	}
	if msg.SequenceNumber != nil {
		entry.SequenceNumber = *msg.SequenceNumber
	}
	if msg.EnqueuedTime != nil {
		entry.EnqueuedAt = *msg.EnqueuedTime
	}
	setIfPtr := func(dst *string, src *string) {
		if src != nil {
			*dst = *src
		}
	}
	setIfPtr(&entry.ContentType, msg.ContentType)
	setIfPtr(&entry.CorrelationID, msg.CorrelationID)
	setIfPtr(&entry.Subject, msg.Subject)
	setIfPtr(&entry.SessionID, msg.SessionID)
	setIfPtr(&entry.DeadLetterReason, msg.DeadLetterReason)
	setIfPtr(&entry.DeadLetterDescription, msg.DeadLetterErrorDescription)
	setIfPtr(&entry.DeadLetterSource, msg.DeadLetterSource)
	setIfPtr(&entry.PartitionKey, msg.PartitionKey)
	setIfPtr(&entry.ReplyTo, msg.ReplyTo)
	setIfPtr(&entry.ReplyToSessionID, msg.ReplyToSessionID)
	setIfPtr(&entry.To, msg.To)
	if msg.EnqueuedSequenceNumber != nil {
		entry.EnqueuedSequenceNumber = *msg.EnqueuedSequenceNumber
	}
	if msg.ExpiresAt != nil {
		entry.ExpiresAt = *msg.ExpiresAt
	}
	if msg.LockedUntil != nil {
		entry.LockedUntil = *msg.LockedUntil
	}
	if msg.ScheduledEnqueueTime != nil {
		entry.ScheduledEnqueueTime = *msg.ScheduledEnqueueTime
	}
	if msg.TimeToLive != nil {
		entry.TimeToLive = *msg.TimeToLive
	}
	if msg.LockToken != [16]byte{} {
		entry.LockToken = formatLockToken(msg.LockToken)
	}
	entry.State = messageStateName(msg.State)
	if len(msg.ApplicationProperties) > 0 {
		entry.AppProperties = make(map[string]string, len(msg.ApplicationProperties))
		for k, v := range msg.ApplicationProperties {
			entry.AppProperties[k] = fmt.Sprintf("%v", v)
		}
	}
	return entry
}

// formatLockToken renders the AMQP lock token in the UUID form the
// portal and the other SDKs show.
func formatLockToken(b [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// messageStateName maps the SDK's message state onto the label the
// portal uses.
func messageStateName(s azservicebus.MessageState) string {
	switch s {
	case azservicebus.MessageStateActive:
		return "Active"
	case azservicebus.MessageStateDeferred:
		return "Deferred"
	case azservicebus.MessageStateScheduled:
		return "Scheduled"
	}
	return fmt.Sprintf("Unknown (%d)", int32(s))
}

type Service struct {
	cred           azcore.TokenCredential
	mu             sync.Mutex
	clients        map[string]*azservicebus.Client
	connStrClients map[string]*azservicebus.Client
	metricsClient  *azquery.MetricsClient
	generation     uint64
}

func NewService(cred azcore.TokenCredential) *Service {
	return &Service{
		cred:           cred,
		clients:        make(map[string]*azservicebus.Client),
		connStrClients: make(map[string]*azservicebus.Client),
	}
}

func (s *Service) Credential() azcore.TokenCredential {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cred
}

// clientCloseTimeout bounds a close that runs in the background: the
// clients a credential swap replaced, or a finished peek's receiver.
const clientCloseTimeout = 5 * time.Second

// SetCredential swaps the credential and clears all cached clients so
// they are re-created with the new identity on next use. The old clients
// are closed in the background: closing is network I/O, and this is
// called from the UI thread.
func (s *Service) SetCredential(cred azcore.TokenCredential) {
	closeOld := s.SwapCredential(cred)
	safego.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), clientCloseTimeout)
		defer cancel()
		closeOld(ctx)
	})
}

// SwapCredential is SetCredential for a caller that has work to finish
// on the old clients first, such as releasing message locks held through
// them. The swap is immediate; the returned function closes the old
// clients and is the caller's to run, off the UI thread.
func (s *Service) SwapCredential(cred azcore.TokenCredential) (closeOld func(context.Context)) {
	s.mu.Lock()
	oldClients := s.clients
	oldConnStrClients := s.connStrClients
	s.cred = cred
	s.clients = make(map[string]*azservicebus.Client)
	s.connStrClients = make(map[string]*azservicebus.Client)
	s.metricsClient = nil
	s.generation++
	s.mu.Unlock()

	return func(ctx context.Context) {
		for _, c := range oldClients {
			_ = c.Close(ctx)
		}
		for _, c := range oldConnStrClients {
			_ = c.Close(ctx)
		}
	}
}

func (s *Service) getClient(fqdn string) (*azservicebus.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if c, ok := s.clients[fqdn]; ok {
		return c, nil
	}

	c, err := azservicebus.NewClient(fqdn, s.cred, nil)
	if err != nil {
		return nil, fmt.Errorf("create service bus client for %s: %w", fqdn, err)
	}

	s.clients[fqdn] = c
	return c, nil
}

func (s *Service) getConnStrClient(ctx context.Context, ns Namespace) (*azservicebus.Client, error) {
	s.mu.Lock()
	if c, ok := s.connStrClients[ns.FQDN]; ok {
		s.mu.Unlock()
		return c, nil
	}
	cred := s.cred
	generation := s.generation
	s.mu.Unlock()

	if strings.TrimSpace(ns.SubscriptionID) == "" || strings.TrimSpace(ns.ResourceGroup) == "" || strings.TrimSpace(ns.Name) == "" {
		return nil, fmt.Errorf("insufficient namespace metadata for connection string fallback")
	}

	nsClient, err := armservicebus.NewNamespacesClient(ns.SubscriptionID, cred, nil)
	if err != nil {
		return nil, fmt.Errorf("create namespaces client for keys: %w", err)
	}

	var ruleName string
	pager := nsClient.NewListAuthorizationRulesPager(ns.ResourceGroup, ns.Name, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list auth rules for %s: %w", ns.Name, err)
		}
		for _, rule := range page.Value {
			if rule != nil && rule.Name != nil {
				ruleName = *rule.Name
				break
			}
		}
		if ruleName != "" {
			break
		}
	}
	if ruleName == "" {
		return nil, fmt.Errorf("no authorization rules found for namespace %s", ns.Name)
	}

	keysResp, err := nsClient.ListKeys(ctx, ns.ResourceGroup, ns.Name, ruleName, nil)
	if err != nil {
		return nil, fmt.Errorf("list keys for %s/%s: %w", ns.Name, ruleName, err)
	}
	if keysResp.PrimaryConnectionString == nil || *keysResp.PrimaryConnectionString == "" {
		return nil, fmt.Errorf("no primary connection string returned for %s/%s", ns.Name, ruleName)
	}

	c, err := azservicebus.NewClientFromConnectionString(*keysResp.PrimaryConnectionString, nil)
	if err != nil {
		return nil, fmt.Errorf("create service bus client from connection string for %s: %w", ns.Name, err)
	}

	s.mu.Lock()
	if s.generation != generation {
		s.mu.Unlock()
		_ = c.Close(ctx)
		return s.getConnStrClient(ctx, ns)
	}
	// Re-check under lock: another goroutine may have raced us.
	if existing, ok := s.connStrClients[ns.FQDN]; ok {
		s.mu.Unlock()
		_ = c.Close(ctx)
		return existing, nil
	}
	s.connStrClients[ns.FQDN] = c
	s.mu.Unlock()

	return c, nil
}

func (s *Service) ListSubscriptions(ctx context.Context, send func([]azure.Subscription)) error {
	return azure.ListSubscriptions(ctx, s.Credential(), send)
}

func (s *Service) ListNamespaces(ctx context.Context, subscriptionID string, send func([]Namespace)) error {
	client, err := armservicebus.NewNamespacesClient(subscriptionID, s.Credential(), nil)
	if err != nil {
		return fmt.Errorf("create namespaces client: %w", err)
	}

	pager := client.NewListPager(nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list namespaces: %w", err)
		}

		var batch []Namespace
		for _, ns := range page.Value {
			if ns == nil || ns.Name == nil {
				continue
			}

			entry := Namespace{
				Name:           *ns.Name,
				SubscriptionID: subscriptionID,
				ResourceGroup:  parseResourceGroup(ns.ID),
			}
			if ns.Properties != nil && ns.Properties.ServiceBusEndpoint != nil {
				entry.FQDN = endpointToFQDN(*ns.Properties.ServiceBusEndpoint)
			}
			if entry.FQDN == "" {
				entry.FQDN = *ns.Name + ".servicebus.windows.net"
			}

			batch = append(batch, entry)
		}
		if len(batch) > 0 {
			send(batch)
		}
	}

	return nil
}

// ListEntities sends the namespace's queues, then its topics. The two
// listings are separate ARM calls, so the topics are fetched while the
// queues stream and handed over once the queues are done: the order stays
// queues first, and send is only ever called from this goroutine.
func (s *Service) ListEntities(ctx context.Context, ns Namespace, send func([]Entity)) error {
	cred := s.Credential()

	type topicsResult struct {
		batches [][]Entity
		err     error
	}
	topicsDone := make(chan topicsResult, 1)
	safego.Go(func() {
		var res topicsResult
		// Deferred so the receive below is answered even if listing panics.
		defer func() { topicsDone <- res }()
		res.err = listTopics(ctx, cred, ns, func(batch []Entity) {
			res.batches = append(res.batches, batch)
		})
	})

	if err := listQueues(ctx, cred, ns, send); err != nil {
		return err
	}

	topics := <-topicsDone
	if topics.err != nil {
		return topics.err
	}
	for _, batch := range topics.batches {
		send(batch)
	}
	return nil
}

func listQueues(ctx context.Context, cred azcore.TokenCredential, ns Namespace, send func([]Entity)) error {
	client, err := armservicebus.NewQueuesClient(ns.SubscriptionID, cred, nil)
	if err != nil {
		return fmt.Errorf("create queues client: %w", err)
	}

	queuePager := client.NewListByNamespacePager(ns.ResourceGroup, ns.Name, nil)
	for queuePager.More() {
		page, err := queuePager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list queues in %s: %w", ns.Name, err)
		}
		var batch []Entity
		for _, q := range page.Value {
			if q == nil || q.Name == nil {
				continue
			}
			e := Entity{Name: *q.Name, Kind: EntityQueue}
			if q.Properties != nil && q.Properties.RequiresSession != nil {
				e.RequiresSession = *q.Properties.RequiresSession
			}
			if q.Properties != nil && q.Properties.CountDetails != nil {
				if q.Properties.CountDetails.ActiveMessageCount != nil {
					e.ActiveMsgCount = *q.Properties.CountDetails.ActiveMessageCount
				}
				if q.Properties.CountDetails.DeadLetterMessageCount != nil {
					e.DeadLetterCount = *q.Properties.CountDetails.DeadLetterMessageCount
				}
			}
			batch = append(batch, e)
		}
		if len(batch) > 0 {
			send(batch)
		}
	}
	return nil
}

func listTopics(ctx context.Context, cred azcore.TokenCredential, ns Namespace, send func([]Entity)) error {
	topicsClient, err := armservicebus.NewTopicsClient(ns.SubscriptionID, cred, nil)
	if err != nil {
		return fmt.Errorf("create topics client: %w", err)
	}

	topicPager := topicsClient.NewListByNamespacePager(ns.ResourceGroup, ns.Name, nil)
	for topicPager.More() {
		page, err := topicPager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list topics in %s: %w", ns.Name, err)
		}
		var batch []Entity
		for _, t := range page.Value {
			if t == nil || t.Name == nil {
				continue
			}
			e := Entity{Name: *t.Name, Kind: EntityTopic}
			if t.Properties != nil && t.Properties.CountDetails != nil {
				if t.Properties.CountDetails.ActiveMessageCount != nil {
					e.ActiveMsgCount = *t.Properties.CountDetails.ActiveMessageCount
				}
				if t.Properties.CountDetails.DeadLetterMessageCount != nil {
					e.DeadLetterCount = *t.Properties.CountDetails.DeadLetterMessageCount
				}
			}
			batch = append(batch, e)
		}
		if len(batch) > 0 {
			send(batch)
		}
	}
	return nil
}

func (s *Service) ListTopicSubscriptions(ctx context.Context, ns Namespace, topicName string, send func([]TopicSubscription)) error {
	client, err := armservicebus.NewSubscriptionsClient(ns.SubscriptionID, s.Credential(), nil)
	if err != nil {
		return fmt.Errorf("create subscriptions client: %w", err)
	}

	pager := client.NewListByTopicPager(ns.ResourceGroup, ns.Name, topicName, nil)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list subscriptions for topic %s: %w", topicName, err)
		}
		var batch []TopicSubscription
		for _, sub := range page.Value {
			if sub == nil || sub.Name == nil {
				continue
			}
			ts := TopicSubscription{Name: *sub.Name}
			if sub.Properties != nil && sub.Properties.RequiresSession != nil {
				ts.RequiresSession = *sub.Properties.RequiresSession
			}
			if sub.Properties != nil && sub.Properties.CountDetails != nil {
				if sub.Properties.CountDetails.ActiveMessageCount != nil {
					ts.ActiveMsgCount = *sub.Properties.CountDetails.ActiveMessageCount
				}
				if sub.Properties.CountDetails.DeadLetterMessageCount != nil {
					ts.DeadLetterCount = *sub.Properties.CountDetails.DeadLetterMessageCount
				}
			}
			batch = append(batch, ts)
		}
		if len(batch) > 0 {
			send(batch)
		}
	}

	return nil
}

// withFallback runs fn with an AAD client. If fn returns an auth error,
// it retries with a connection-string client (fetched via the
// control-plane ListKeys API). The label is used to contextualize the
// final error if both paths fail.
func (s *Service) withFallback(ctx context.Context, ns Namespace, label string, fn func(*azservicebus.Client) error) error {
	aad, err := s.getClient(ns.FQDN)
	if err != nil {
		return err
	}
	err = fn(aad)
	if err == nil || errors.Is(err, errDeliveryUncertain) || !isAuthError(err) {
		return err
	}

	fb, fbErr := s.getConnStrClient(ctx, ns)
	if fbErr != nil {
		return fmt.Errorf("%s with AAD failed: %v; connection string fallback failed: %w", label, err, fbErr)
	}
	if err := fn(fb); err != nil {
		return fmt.Errorf("%s with connection string fallback: %w", label, err)
	}
	return nil
}

// dropClients forgets the cached clients for a namespace so the next
// call builds fresh ones, closing the old ones in the background. The
// SDK hands back its cached AMQP connection without checking it is
// alive and only replaces it from inside its own retry loop; the
// session accept never enters that loop, so a connection the broker
// closed for idleness (no links for 60 s) fails every accept until the
// client is rebuilt.
func (s *Service) dropClients(fqdn string) {
	s.mu.Lock()
	old := []*azservicebus.Client{s.clients[fqdn], s.connStrClients[fqdn]}
	delete(s.clients, fqdn)
	delete(s.connStrClients, fqdn)
	s.mu.Unlock()
	for _, c := range old {
		if c == nil {
			continue
		}
		go func(c *azservicebus.Client) {
			ctx, cancel := context.WithTimeout(context.Background(), sessionCloseTimeout)
			defer cancel()
			_ = c.Close(ctx)
		}(c)
	}
}

// withSessionRecovery is withFallback for the session walks: a
// connection-lost failure discards the namespace's cached clients and
// runs fn once more on fresh ones. Plain receivers recover inside the
// SDK's retry loop and do not need this.
func (s *Service) withSessionRecovery(ctx context.Context, ns Namespace, label string, fn func(*azservicebus.Client) error) error {
	err := s.withFallback(ctx, ns, label, fn)
	if err == nil || ctx.Err() != nil || errors.Is(err, errDeliveryUncertain) || !isConnectionLost(err) {
		return err
	}
	s.dropClients(ns.FQDN)
	return s.withFallback(ctx, ns, label, fn)
}

func isConnectionLost(err error) bool {
	var sbErr *azservicebus.Error
	return errors.As(err, &sbErr) && sbErr.Code == azservicebus.CodeConnectionLost
}

// PeekQueueMessages peeks up to maxCount messages. requiresSession
// selects the session walk for the active queue; the DLQ sub-queue is
// never session-aware, so it always uses a plain receiver.
func (s *Service) PeekQueueMessages(ctx context.Context, ns Namespace, queueName string, maxCount int, deadLetter, requiresSession bool, fromSequenceNumber int64, send func([]PeekedMessage)) error {
	if requiresSession && !deadLetter {
		return s.withSessionRecovery(ctx, ns, "peek queue "+queueName, func(c *azservicebus.Client) error {
			return peekSessions(ctx, queueSessionAccepter(c, queueName), maxCount, fromSequenceNumber, send)
		})
	}
	return s.withFallback(ctx, ns, "peek queue "+queueName, func(c *azservicebus.Client) error {
		return s.peekQueue(ctx, c, queueName, maxCount, deadLetter, fromSequenceNumber, send)
	})
}

// closeInBackground closes a peek's receiver without making the caller
// wait. A peek holds no locks, so nothing depends on the link being gone,
// and closing it is round trips the peeked messages would otherwise sit
// behind.
func closeInBackground(receiver *azservicebus.Receiver) {
	safego.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), clientCloseTimeout)
		defer cancel()
		_ = receiver.Close(ctx)
	})
}

func (s *Service) peekQueue(ctx context.Context, client *azservicebus.Client, queueName string, maxCount int, deadLetter bool, fromSequenceNumber int64, send func([]PeekedMessage)) error {
	receiver, err := newReceiver(client, queueName, "", deadLetter)
	if err != nil {
		return fmt.Errorf("create queue receiver for %s: %w", queueName, err)
	}
	defer closeInBackground(receiver)
	return peekMessages(ctx, receiver, maxCount, fromSequenceNumber, send)
}

// PeekSubscriptionMessages is PeekQueueMessages for a topic
// subscription; requiresSession is the subscription's own flag.
func (s *Service) PeekSubscriptionMessages(ctx context.Context, ns Namespace, topicName, subName string, maxCount int, deadLetter, requiresSession bool, fromSequenceNumber int64, send func([]PeekedMessage)) error {
	label := fmt.Sprintf("peek subscription %s/%s", topicName, subName)
	if requiresSession && !deadLetter {
		return s.withSessionRecovery(ctx, ns, label, func(c *azservicebus.Client) error {
			return peekSessions(ctx, subscriptionSessionAccepter(c, topicName, subName), maxCount, fromSequenceNumber, send)
		})
	}
	return s.withFallback(ctx, ns, label, func(c *azservicebus.Client) error {
		return s.peekSubscription(ctx, c, topicName, subName, maxCount, deadLetter, fromSequenceNumber, send)
	})
}

func (s *Service) peekSubscription(ctx context.Context, client *azservicebus.Client, topicName, subName string, maxCount int, deadLetter bool, fromSequenceNumber int64, send func([]PeekedMessage)) error {
	receiver, err := newReceiver(client, topicName, subName, deadLetter)
	if err != nil {
		return fmt.Errorf("create subscription receiver for %s/%s: %w", topicName, subName, err)
	}
	defer closeInBackground(receiver)
	return peekMessages(ctx, receiver, maxCount, fromSequenceNumber, send)
}

// ReceivedMessages holds the result of a receive-with-lock operation.
// The caller owns the receiver and must Close it when done. While open,
// messages can be completed (removed) or abandoned (lock released).
type LockedMessage struct {
	ID     string
	LockID string
	raw    *azservicebus.ReceivedMessage
	// settler is the receiver that holds this message's lock. A plain
	// receive shares one across the batch; a session receive gives each
	// message the session receiver that accepted it, because a lock can
	// only be settled through the link that took it.
	settler settler
}

// settler is what a locked message needs from its receiver. Both the
// plain Receiver and the SessionReceiver satisfy it.
type settler interface {
	CompleteMessage(ctx context.Context, message *azservicebus.ReceivedMessage, options *azservicebus.CompleteMessageOptions) error
	AbandonMessage(ctx context.Context, message *azservicebus.ReceivedMessage, options *azservicebus.AbandonMessageOptions) error
	Close(ctx context.Context) error
}

type ReceivedMessages struct {
	mu       sync.Mutex
	messages []LockedMessage
	// receivers are every link holding locks in this set: one for a
	// plain receive, one per accepted session otherwise. Close releases
	// them all.
	receivers []settler
}

func lockReceivedMessages(messages []*azservicebus.ReceivedMessage, st settler) []LockedMessage {
	session := atomic.AddUint64(&lockedMessageSessionCounter, 1)
	locked := make([]LockedMessage, len(messages))
	for i, msg := range messages {
		locked[i] = LockedMessage{ID: msg.MessageID, LockID: fmt.Sprintf("%d:%d", session, i), raw: msg, settler: st}
	}
	return locked
}

// settleComplete completes a locked message through its own receiver.
func settleComplete(ctx context.Context, msg LockedMessage) error {
	if msg.settler == nil {
		return fmt.Errorf("complete locked message %q: receiver is nil", msg.operationID())
	}
	return msg.settler.CompleteMessage(ctx, msg.raw, nil)
}

// settleConcurrency bounds how many settlements are in flight at once.
// Each one is a round trip to the broker, and the SDK's settlement calls
// are safe to run concurrently on one receiver; settling one at a time
// made every bulk action cost a round trip per message.
const settleConcurrency = 16

// settleEach calls settle for every index in [0, n), at most
// settleConcurrency at a time, and returns each call's error by index.
func settleEach(n int, settle func(i int) error) []error {
	errs := make([]error, n)
	slots := make(chan struct{}, settleConcurrency)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		slots <- struct{}{}
		wg.Add(1)
		safego.Go(func() {
			defer wg.Done()
			defer func() { <-slots }()
			errs[i] = settle(i)
		})
	}
	wg.Wait()
	return errs
}

// CompleteByIDs completes the locked messages with the given operation
// IDs concurrently. It attempts every one, so a single failure (an expired
// lock, say) does not leave the rest unsettled, and returns the IDs that
// completed, in the order given, with the first error.
func (r *ReceivedMessages) CompleteByIDs(ctx context.Context, ids []string) ([]string, error) {
	if r == nil {
		return nil, fmt.Errorf("complete locked messages: no locked messages")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(ids) > 0 && len(r.receivers) == 0 {
		return nil, fmt.Errorf("complete locked message %q: receiver is nil", ids[0])
	}
	return r.completeIDsLocked(ctx, ids, settleComplete)
}

// completeIDsLocked is CompleteByIDs with the lock held and the settle
// call injected. Each ID claims its own message before anything is
// settled, so duplicate IDs settle distinct messages and the concurrent
// settlements never share a slice element.
func (r *ReceivedMessages) completeIDsLocked(ctx context.Context, ids []string, complete func(context.Context, LockedMessage) error) ([]string, error) {
	claimed := make([]int, len(ids))
	taken := make(map[int]bool, len(ids))
	for n, id := range ids {
		claimed[n] = -1
		for i := range r.messages {
			if !taken[i] && r.messages[i].raw != nil && r.messages[i].matchesOperationID(id) {
				claimed[n] = i
				taken[i] = true
				break
			}
		}
	}

	errs := settleEach(len(ids), func(n int) error {
		i := claimed[n]
		if i < 0 {
			return fmt.Errorf("complete locked message %q: message ID not found", ids[n])
		}
		if err := complete(ctx, r.messages[i]); err != nil {
			return err
		}
		r.messages[i].raw = nil
		return nil
	})

	var completed []string
	var firstErr error
	for n, err := range errs {
		if err == nil {
			completed = append(completed, ids[n])
		} else if firstErr == nil {
			firstErr = err
		}
	}
	return completed, firstErr
}

func (m LockedMessage) matchesOperationID(id string) bool {
	if m.LockID != "" {
		return m.LockID == id
	}
	return m.ID == id
}

func (m LockedMessage) operationID() string {
	if m.LockID != "" {
		return m.LockID
	}
	return m.ID
}

func (m LockedMessage) OperationID() string {
	return m.operationID()
}

func (r *ReceivedMessages) MessagesSnapshot() []LockedMessage {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]LockedMessage, len(r.messages))
	copy(out, r.messages)
	return out
}

func (r *ReceivedMessages) RemoveByID(id string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, msg := range r.messages {
		if !msg.matchesOperationID(id) {
			continue
		}
		copy(r.messages[i:], r.messages[i+1:])
		r.messages[len(r.messages)-1] = LockedMessage{}
		r.messages = r.messages[:len(r.messages)-1]
		return true
	}
	return false
}

func (r *ReceivedMessages) Len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.messages)
}

func (r *ReceivedMessages) abandonAllLocked(ctx context.Context) {
	settleEach(len(r.messages), func(i int) error {
		msg := &r.messages[i]
		if msg.raw != nil && msg.settler != nil {
			_ = msg.settler.AbandonMessage(ctx, msg.raw, nil)
			msg.raw = nil
		}
		return nil
	})
}

// Close abandons all messages and closes every receiver holding locks.
func (r *ReceivedMessages) Close(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.receivers) == 0 {
		return
	}
	r.abandonAllLocked(ctx)
	for _, rc := range r.receivers {
		_ = rc.Close(ctx)
	}
	r.receivers = nil
}

func (r *ReceivedMessages) PeekedMessages() []PeekedMessage {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	peeked := make([]PeekedMessage, 0, len(r.messages))
	for _, locked := range r.messages {
		if locked.raw == nil {
			peeked = append(peeked, PeekedMessage{MessageID: locked.ID, LockID: locked.LockID})
			continue
		}
		entry := peekedFromReceived(locked.raw)
		entry.MessageID = locked.ID
		entry.LockID = locked.LockID
		peeked = append(peeked, entry)
	}
	return peeked
}

// newReceiver creates a receiver for a queue (subName == "") or topic
// subscription (subName != ""), optionally targeting the dead-letter
// sub-queue.
func newReceiver(client *azservicebus.Client, entityName, subName string, deadLetter bool) (*azservicebus.Receiver, error) {
	opts := &azservicebus.ReceiverOptions{ReceiveMode: azservicebus.ReceiveModePeekLock}
	if deadLetter {
		opts.SubQueue = azservicebus.SubQueueDeadLetter
	}
	if subName == "" {
		return client.NewReceiverForQueue(entityName, opts)
	}
	return client.NewReceiverForSubscription(entityName, subName, opts)
}

// Receive locks up to maxCount messages from a queue or subscription
// with peek-lock semantics. Pass subName == "" to receive from a queue;
// pass deadLetter == true to target the dead-letter sub-queue. The
// caller owns the returned Receiver and must Close it when done.
//
// requiresSession routes the active side of a session-enabled entity
// through the session walk, which locks whole sessions rather than
// single messages; the DLQ is never session-aware.
func (s *Service) Receive(ctx context.Context, ns Namespace, entityName, subName string, deadLetter, requiresSession bool, maxCount int) (*ReceivedMessages, error) {
	var result *ReceivedMessages
	if requiresSession && !deadLetter {
		err := s.withSessionRecovery(ctx, ns, receiveLabel(entityName, subName, deadLetter), func(c *azservicebus.Client) error {
			r, err := receiveSessions(ctx, sessionAccepterFor(c, entityName, subName), maxCount)
			if err != nil {
				return err
			}
			result = r
			return nil
		})
		if err != nil {
			return nil, err
		}
		return result, nil
	}
	err := s.withFallback(ctx, ns, receiveLabel(entityName, subName, deadLetter), func(c *azservicebus.Client) error {
		receiver, err := newReceiver(c, entityName, subName, deadLetter)
		if err != nil {
			return fmt.Errorf("create receiver: %w", err)
		}
		messages, err := receiveUpTo(ctx, receiver, maxCount)
		if err != nil {
			receiver.Close(ctx)
			return fmt.Errorf("receive messages: %w", err)
		}
		result = &ReceivedMessages{messages: lockReceivedMessages(messages, receiver), receivers: []settler{receiver}}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// lockReceiver is what receiveUpTo needs: a plain Receiver or a session
// handle.
type lockReceiver interface {
	PeekMessages(ctx context.Context, maxMessageCount int, options *azservicebus.PeekMessagesOptions) ([]*azservicebus.ReceivedMessage, error)
	ReceiveMessages(ctx context.Context, maxMessages int, options *azservicebus.ReceiveMessagesOptions) ([]*azservicebus.ReceivedMessage, error)
}

// receiveRoundTimeout bounds one receive round once messages are known
// to exist; a silent round means the rest are not receivable (locked by
// another consumer, scheduled, deferred).
const receiveRoundTimeout = 5 * time.Second

// receiveUpTo locks up to want messages. The SDK's ReceiveMessages
// returns as soon as the first message lands plus a 20 ms grace, which
// on a real link is usually a single message no matter how many were
// asked for. So: peek to learn how many are there, then receive in
// rounds until that many are held or a round comes back empty. An
// entity with nothing to peek returns at once without a receive.
func receiveUpTo(ctx context.Context, r lockReceiver, want int) ([]*azservicebus.ReceivedMessage, error) {
	available, err := countPeekable(ctx, r, want)
	if err != nil {
		return nil, fmt.Errorf("peek before receive: %w", err)
	}
	want = available
	var got []*azservicebus.ReceivedMessage
	for len(got) < want {
		rctx, cancel := context.WithTimeout(ctx, receiveRoundTimeout)
		batch, err := r.ReceiveMessages(rctx, want-len(got), &azservicebus.ReceiveMessagesOptions{
			TimeAfterFirstMessage: time.Second,
		})
		cancel()
		got = append(got, batch...)
		if err != nil && len(batch) == 0 {
			if ctx.Err() != nil {
				return got, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				break
			}
			return got, err
		}
	}
	return got, nil
}

// countPeekable reports how many messages, up to want, a peek can see.
// One peek may come back short of what was asked while more remain (the
// broker caps a batch by response size), so it peeks on from the last
// sequence number until want is reached or a peek returns nothing.
func countPeekable(ctx context.Context, r lockReceiver, want int) (int, error) {
	count := 0
	var opts *azservicebus.PeekMessagesOptions
	for count < want {
		peeked, err := r.PeekMessages(ctx, want-count, opts)
		if err != nil {
			return count, err
		}
		if len(peeked) == 0 {
			break
		}
		count += len(peeked)
		last := peeked[len(peeked)-1].SequenceNumber
		if last == nil {
			break
		}
		next := *last + 1
		opts = &azservicebus.PeekMessagesOptions{FromSequenceNumber: &next}
	}
	return count, nil
}

func receiveLabel(entityName, subName string, deadLetter bool) string {
	target := entityName
	if subName != "" {
		target = entityName + "/" + subName
	}
	kind := "receive from"
	if deadLetter {
		kind = "receive from DLQ"
	}
	return fmt.Sprintf("%s %s", kind, target)
}

// toSendableMessage converts a received message to a sendable message,
// preserving properties like SessionID, ContentType, etc.
func toSendableMessage(orig *azservicebus.ReceivedMessage) *azservicebus.Message {
	msg := &azservicebus.Message{
		Body:             orig.Body,
		SessionID:        orig.SessionID,
		ContentType:      orig.ContentType,
		CorrelationID:    orig.CorrelationID,
		Subject:          orig.Subject,
		MessageID:        &orig.MessageID,
		To:               orig.To,
		ReplyTo:          orig.ReplyTo,
		ReplyToSessionID: orig.ReplyToSessionID,
	}
	if len(orig.ApplicationProperties) > 0 {
		msg.ApplicationProperties = orig.ApplicationProperties
	}
	return msg
}

func (s *Service) RequeueLockedByID(ctx context.Context, ns Namespace, queueOrTopicName string, locked *ReceivedMessages, ids map[string]struct{}) ([]string, error) {
	if locked == nil {
		return nil, fmt.Errorf("requeue locked messages: no locked messages")
	}
	locked.mu.Lock()
	defer locked.mu.Unlock()

	toRequeue := make([]*azservicebus.ReceivedMessage, 0, len(ids))
	selectedIDs := make([]string, 0, len(ids))
	for _, msg := range locked.messages {
		operationID := msg.operationID()
		if _, ok := ids[operationID]; !ok {
			continue
		}
		if msg.raw == nil {
			return nil, fmt.Errorf("requeue locked message %q: raw message is nil", operationID)
		}
		toRequeue = append(toRequeue, msg.raw)
		selectedIDs = append(selectedIDs, operationID)
	}
	if len(selectedIDs) > 0 && len(locked.receivers) == 0 {
		return nil, fmt.Errorf("complete locked message %q: receiver is nil", selectedIDs[0])
	}

	err := s.withFallback(ctx, ns, "send batch to "+queueOrTopicName, func(c *azservicebus.Client) error {
		return s.sendBatch(ctx, c, queueOrTopicName, toRequeue)
	})
	if err != nil {
		return nil, err
	}

	completed, err := locked.completeIDsLocked(ctx, selectedIDs, settleComplete)
	return completed, settlementError(len(selectedIDs), len(completed), err)
}

func (s *Service) sendBatch(ctx context.Context, client *azservicebus.Client, name string, messages []*azservicebus.ReceivedMessage) error {
	sender, err := client.NewSender(name, nil)
	if err != nil {
		return fmt.Errorf("create sender for %s: %w", name, err)
	}
	defer sender.Close(ctx)
	return sendMessagesBatched(ctx, sender, messages)
}

// Sending and completing are separate operations. Once delivery is possible,
// replaying the operation on a fresh connection can duplicate messages.
var errDeliveryUncertain = errors.New("check the destination before retrying to avoid duplicates")

func settlementError(sent, completed int, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%d sent but completion unconfirmed: %w: %w", sent-completed, errDeliveryUncertain, err)
}

// sendMessagesBatched sends messages through sender using message
// batching. When a batch fills up it's flushed and a new one started.
// A single message that's too large for an empty batch is returned as
// an error rather than silently dropped.
func sendMessagesBatched(ctx context.Context, sender *azservicebus.Sender, messages []*azservicebus.ReceivedMessage) (err error) {
	original := len(messages)
	defer func() {
		if err != nil && len(messages) < original {
			err = fmt.Errorf("%d already sent: %w: %w", original-len(messages), errDeliveryUncertain, err)
		}
	}()
	for len(messages) > 0 {
		batch, err := sender.NewMessageBatch(ctx, nil)
		if err != nil {
			return fmt.Errorf("create message batch: %w", err)
		}
		for _, orig := range messages {
			if err := batch.AddMessage(toSendableMessage(orig), nil); err != nil {
				if batch.NumMessages() == 0 {
					return fmt.Errorf("add message %s to empty batch: %w", orig.MessageID, err)
				}
				break
			}
		}
		if err := sender.SendMessageBatch(ctx, batch, nil); err != nil {
			if len(messages) == original && !isAuthError(err) {
				return fmt.Errorf("send batch: %w: %w", errDeliveryUncertain, err)
			}
			return fmt.Errorf("send batch: %w", err)
		}
		messages = messages[batch.NumMessages():]
	}
	return nil
}

// resendAll receives all messages from a receiver, batch-sends them to
// targetName via the given client, and completes the originals. The sender
// and receiver are kept open for the entire operation to avoid repeated
// AMQP handshakes. When maxMessages > 0 the loop stops after that many
// messages to avoid infinite cycles when a consumer immediately dead-letters
// resent messages. Returns the number of messages successfully resent.
//
// The SDK reports a drained source only as a receive that sits out its
// whole timeout. maxMessages comes from a count that can be stale, so
// after the first round a peek checks for more before receiving again: an
// empty source then ends the loop at once. The first round is not
// guarded; callers that have not looked yet use hasPeekable themselves.
func (s *Service) resendAll(ctx context.Context, client *azservicebus.Client, receiver bulkReceiver, targetName string, batchSize, maxMessages int) (int, error) {
	sender, err := client.NewSender(targetName, nil)
	if err != nil {
		return 0, fmt.Errorf("create sender for %s: %w", targetName, err)
	}
	defer sender.Close(ctx)

	total := 0
	for {
		// Ask for no more than is still wanted: a receive that gets all it
		// asked for returns at once instead of waiting out
		// TimeAfterFirstMessage.
		want := batchSize
		if maxMessages > 0 && maxMessages-total < want {
			want = maxMessages - total
		}
		if want <= 0 {
			break
		}

		// The first receive also covers setting up the link, so it gets
		// the longer wait.
		timeout := 15 * time.Second
		if total > 0 {
			more, err := hasPeekable(ctx, receiver)
			if err != nil {
				return total, fmt.Errorf("peek before receive: %w", err)
			}
			if !more {
				break
			}
			timeout = receiveRoundTimeout
		}

		receiveCtx, receiveCancel := context.WithTimeout(ctx, timeout)
		messages, err := receiver.ReceiveMessages(receiveCtx, want, &azservicebus.ReceiveMessagesOptions{
			TimeAfterFirstMessage: 1 * time.Second,
		})
		receiveCancel()
		if err != nil && len(messages) == 0 {
			// A silent receive is DeadlineExceeded on the per-receive
			// context (the SDK never returns (nil, nil)): what is left is
			// not receivable. Anything else — auth failure, connection
			// loss, parent cancellation — is a real error and must not be
			// reported as success.
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				break
			}
			return total, fmt.Errorf("receive messages: %w", err)
		}
		if len(messages) == 0 {
			break
		}

		if err := sendMessagesBatched(ctx, sender, messages); err != nil {
			return total, err
		}

		n, err := completeAll(ctx, receiver, messages)
		total += n
		if err != nil {
			return total, settlementError(len(messages), n, err)
		}
	}
	return total, nil
}

// completeAll completes messages concurrently and returns how many
// completed, with the first error.
func completeAll(ctx context.Context, receiver bulkReceiver, messages []*azservicebus.ReceivedMessage) (int, error) {
	errs := settleEach(len(messages), func(i int) error {
		return receiver.CompleteMessage(ctx, messages[i], nil)
	})
	completed := 0
	var firstErr error
	for i, err := range errs {
		if err == nil {
			completed++
		} else if firstErr == nil {
			firstErr = fmt.Errorf("complete message %s: %w", messages[i].MessageID, err)
		}
	}
	return completed, firstErr
}

// firstSequenceNumber is where a peek of a whole entity starts.
const firstSequenceNumber int64 = 1

// hasPeekable reports whether the source holds any message at all. It
// always peeks from the start: a receiver otherwise carries on from the
// last message it peeked and would miss one that became available again
// behind that point.
func hasPeekable(ctx context.Context, r messagePeeker) (bool, error) {
	from := firstSequenceNumber
	peeked, err := r.PeekMessages(ctx, 1, &azservicebus.PeekMessagesOptions{FromSequenceNumber: &from})
	if err != nil {
		return false, err
	}
	return len(peeked) > 0, nil
}

// ResendAllFromDLQ receives all DLQ messages and resends them to the target
// entity using a single receiver and sender for the entire operation.
// expectedCount is used to clamp the receive batch size when known (pass 0 to use the default).
func (s *Service) ResendAllFromDLQ(ctx context.Context, ns Namespace, entityName, subName, targetName string, expectedCount int) (int, error) {
	var total int
	err := s.withFallback(ctx, ns, "resend DLQ", func(c *azservicebus.Client) error {
		n, err := s.resendAllFromDLQ(ctx, c, entityName, subName, targetName, expectedCount)
		total = n
		return err
	})
	return total, err
}

func (s *Service) resendAllFromDLQ(ctx context.Context, client *azservicebus.Client, entityName, subName, targetName string, expectedCount int) (int, error) {
	receiver, err := newReceiver(client, entityName, subName, true)
	if err != nil {
		return 0, fmt.Errorf("create DLQ receiver: %w", err)
	}
	defer receiver.Close(ctx)

	found, err := hasPeekable(ctx, receiver)
	if err != nil {
		return 0, fmt.Errorf("peek DLQ: %w", err)
	}
	if !found {
		return 0, nil
	}

	batchSize := 50
	if expectedCount > 0 && expectedCount < batchSize {
		batchSize = expectedCount
	}
	return s.resendAll(ctx, client, receiver, targetName, batchSize, expectedCount)
}

// ResendAllFromSource receives all messages from a source (active or DLQ) and
// resends them to a target entity using a single receiver and sender.
//
// The send side needs its own credential. For same-namespace moves
// (the dominant DLQ→main-queue case) we reuse whichever client the
// receiver successfully authenticated with — the conn-string fallback
// uses RootManageSharedAccessKey, which carries Send rights, so a source
// that authenticated via fallback can also send. AAD-only target clients
// silently fail with "Send claim required" when the caller has data-plane
// Receiver but not Sender role on the target.
//
// Cross-namespace moves still build the target client via AAD only; if
// the target rejects on auth, the operation fails. A second-level
// fallback for cross-NS would need a per-target conn-string lookup —
// added when there's a real use case for it.
//
// requiresSession selects the session walk for a session-enabled
// entity's active side: each session is accepted, drained into the
// target, and released before the next.
func (s *Service) ResendAllFromSource(ctx context.Context, ns Namespace, entityName, subName string, deadLetter, requiresSession bool, targetNS Namespace, targetName string, expectedCount int) (int, error) {
	sameNS := strings.EqualFold(ns.FQDN, targetNS.FQDN)

	var crossNSTarget *azservicebus.Client
	if !sameNS {
		c, err := s.getClient(targetNS.FQDN)
		if err != nil {
			return 0, err
		}
		crossNSTarget = c
	}

	var total int
	if requiresSession && !deadLetter {
		// total accumulates: a retry after a dropped connection carries
		// on from the sessions already drained.
		err := s.withSessionRecovery(ctx, ns, "resend from source", func(c *azservicebus.Client) error {
			batchSize := 50
			remaining := expectedCount
			if remaining > 0 {
				remaining -= total
				if remaining <= 0 {
					return nil
				}
				if remaining < batchSize {
					batchSize = remaining
				}
			}
			targetClient := crossNSTarget
			if sameNS {
				targetClient = c
			}
			n, err := s.resendAllSessions(ctx, targetClient, sessionAccepterFor(c, entityName, subName), targetName, batchSize, remaining)
			total += n
			return err
		})
		return total, err
	}
	err := s.withFallback(ctx, ns, "resend from source", func(c *azservicebus.Client) error {
		batchSize := 50
		if expectedCount > 0 && expectedCount < batchSize {
			batchSize = expectedCount
		}
		targetClient := crossNSTarget
		if sameNS {
			targetClient = c
		}
		receiver, err := newReceiver(c, entityName, subName, deadLetter)
		if err != nil {
			return fmt.Errorf("create receiver: %w", err)
		}
		defer receiver.Close(ctx)
		found, err := hasPeekable(ctx, receiver)
		if err != nil {
			return fmt.Errorf("peek source: %w", err)
		}
		if !found {
			return nil
		}
		n, err := s.resendAll(ctx, targetClient, receiver, targetName, batchSize, expectedCount)
		total = n
		return err
	})
	return total, err
}

func isAuthError(err error) bool {
	var sbErr *azservicebus.Error
	if errors.As(err, &sbErr) {
		return sbErr.Code == azservicebus.CodeUnauthorizedAccess
	}
	return false
}

func peekMessages(ctx context.Context, receiver *azservicebus.Receiver, maxCount int, fromSequenceNumber int64, send func([]PeekedMessage)) error {
	return peekUpTo(ctx, receiver, maxCount, fromSequenceNumber, send)
}

// messagePeeker is the peek half of a receiver.
type messagePeeker interface {
	PeekMessages(ctx context.Context, maxMessageCount int, options *azservicebus.PeekMessagesOptions) ([]*azservicebus.ReceivedMessage, error)
}

// peekUpTo peeks up to maxCount messages and sends them as one batch.
// One peek may come back short of what was asked while more remain (the
// broker caps a batch by response size), which a large maxCount makes
// likely, so it peeks on from the last sequence number until maxCount
// is reached or a peek returns nothing.
func peekUpTo(ctx context.Context, r messagePeeker, maxCount int, fromSequenceNumber int64, send func([]PeekedMessage)) error {
	var opts *azservicebus.PeekMessagesOptions
	if fromSequenceNumber > 0 {
		opts = &azservicebus.PeekMessagesOptions{FromSequenceNumber: &fromSequenceNumber}
	}
	var messages []PeekedMessage
	for len(messages) < maxCount {
		peeked, err := r.PeekMessages(ctx, maxCount-len(messages), opts)
		if err != nil {
			return fmt.Errorf("peek messages: %w", err)
		}
		if len(peeked) == 0 {
			break
		}
		for _, msg := range peeked {
			messages = append(messages, peekedFromReceived(msg))
		}
		last := peeked[len(peeked)-1].SequenceNumber
		if last == nil {
			break
		}
		next := *last + 1
		opts = &azservicebus.PeekMessagesOptions{FromSequenceNumber: &next}
	}
	if len(messages) > 0 {
		send(messages)
	}
	return nil
}

func truncateBody(body []byte, max int) string {
	if len(body) == 0 {
		return ""
	}
	if len(body) <= max {
		return string(body)
	}
	return string(body[:max]) + "..."
}

func parseResourceGroup(id *string) string {
	if id == nil {
		return ""
	}
	parts := strings.Split(*id, "/")
	for i, part := range parts {
		if strings.EqualFold(part, "resourceGroups") && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

func endpointToFQDN(endpoint string) string {
	endpoint = strings.TrimPrefix(endpoint, "https://")
	endpoint = strings.TrimPrefix(endpoint, "http://")
	endpoint = strings.TrimSuffix(endpoint, "/")
	endpoint = strings.TrimSuffix(endpoint, ":443")
	return endpoint
}
