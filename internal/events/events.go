// Package events carries live state inside the core: observation and the
// change engine publish what changed, and each WebSocket connection
// subscribes. One core is one process, so nothing travels further.
package events

import "sync"

// The kinds of things an event names.
const (
	Machine = "machine"
	Cluster = "cluster"
	// Kubernetes names a Kubernetes cluster.
	Kubernetes = "kubernetes"
	Change     = "change"
	Backup     = "backup"    // A backup ended; its ID is zero.
	Update     = "update"    // What Lanvoy knows of updates changed; its ID is zero.
	Flag       = "flag"      // A flag was raised, changed or cleared; its ID is zero.
	Plan       = "plan"      // The address plan was edited; its ID is zero.
	Catalog    = "catalog"   // A catalog image's state changed; its ID is zero.
	Inventory  = "inventory" // The inventory was edited; its ID is zero.
	Note       = "note"      // A note was saved; its ID is zero.
	Export     = "export"    // The documentation's daily export changed; its ID is zero.
)

// Event names something that changed; subscribers fetch it again.
type Event struct {
	Kind string
	ID   int64
}

// Buffer is how many events a subscriber may fall behind before it is
// dropped; a dropped subscriber reconnects and fetches everything again.
const Buffer = 256

// Broker hands each published event to every subscriber.
type Broker struct {
	mu          sync.Mutex
	subscribers map[chan Event]struct{}
}

// NewBroker returns a Broker with no subscribers.
func NewBroker() *Broker {
	return &Broker{subscribers: map[chan Event]struct{}{}}
}

// Subscribe returns the events published from now on, and a function that
// ends the subscription. The channel closes when the subscription ends, or
// when the subscriber falls too far behind.
func (b *Broker) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, Buffer)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() { b.drop(ch) }
}

// Publish hands e to every subscriber without waiting for any.
func (b *Broker) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subscribers {
		select {
		case ch <- e:
		default:
			delete(b.subscribers, ch)
			close(ch)
		}
	}
}

func (b *Broker) drop(ch chan Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.subscribers[ch]; ok {
		delete(b.subscribers, ch)
		close(ch)
	}
}
