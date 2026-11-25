package events

import "testing"

func TestEverySubscriberGetsEachEvent(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	first, endFirst := b.Subscribe()
	second, endSecond := b.Subscribe()
	defer endSecond()

	b.Publish(Event{Kind: Machine, ID: 3})
	for name, ch := range map[string]<-chan Event{"first": first, "second": second} {
		if e := <-ch; e != (Event{Kind: Machine, ID: 3}) {
			t.Errorf("the %s subscriber got %+v, want machine 3", name, e)
		}
	}

	endFirst()
	if _, open := <-first; open {
		t.Error("an ended subscription still delivers")
	}
	endFirst() // Ending twice does no harm.
	b.Publish(Event{Kind: Change, ID: 12})
	if e := <-second; e.ID != 12 {
		t.Errorf("the remaining subscriber got %+v, want change 12", e)
	}
}

func TestASubscriberFarBehindIsDropped(t *testing.T) {
	t.Parallel()
	b := NewBroker()
	slow, end := b.Subscribe()
	defer end()

	for i := range Buffer + 1 {
		b.Publish(Event{Kind: Change, ID: int64(i)})
	}
	received := 0
	for range slow {
		received++
	}
	if received != Buffer {
		t.Errorf("the slow subscriber got %d events before its channel closed, want %d", received, Buffer)
	}
}
