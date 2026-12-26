package publish_test

import (
	"context"
	"testing"
	"time"

	"zettel/daemon/internal/publish"
)

// retireBound bounds a wait for a subscriber's pump to leave: a goroutine
// switch, measured in microseconds.
const retireBound = 5 * time.Second

// publication is what a Topic and an Events share on the way out.
type publication interface {
	RetireWhenIdle(then func())
	Retired() bool
	Subscribers() int
}

// subscribeTo subscribes to P under CTX and answers its channel.
func subscribeTo(ctx context.Context, p publication) <-chan int {
	switch p := p.(type) {
	case *publish.Topic[int]:
		return p.Subscribe(ctx)
	case *publish.Events[int]:
		return p.Subscribe(ctx)
	}
	panic("unknown publication")
}

// TestRetireWhenIdle covers when a publication retires, for a Topic and an
// Events alike.
func TestRetireWhenIdle(t *testing.T) {
	kinds := []struct {
		name  string
		build func() publication
	}{
		{"topic", func() publication { return &publish.Topic[int]{} }},
		{"latest-only topic", func() publication { return publish.NewLatestOnly[int]() }},
		{"events", func() publication { return &publish.Events[int]{} }},
	}
	tests := []struct {
		name string
		// before and after subscribe before and after the owner asks.
		before, after int
		// leave is how many of them then end.
		leave       int
		wantRetired bool
	}{
		{name: "with no subscriber it retires at once", wantRetired: true},
		{name: "a subscriber holds it off", before: 1},
		{name: "its last subscriber's end retires it", before: 1, leave: 1, wantRetired: true},
		{name: "one of two subscribers' end does not", before: 2, leave: 1},
		{name: "a subscriber that arrives while one stands holds it off too", before: 1, after: 1, leave: 1},
		{name: "the later subscriber's end retires it", before: 1, after: 1, leave: 2, wantRetired: true},
	}
	for _, kind := range kinds {
		for _, tt := range tests {
			t.Run(kind.name+"/"+tt.name, func(t *testing.T) {
				// Arrange.
				p := kind.build()
				var ends []context.CancelFunc
				var channels []<-chan int
				subscribe := func(n int) {
					for range n {
						ctx, cancel := context.WithCancel(context.Background())
						t.Cleanup(cancel)
						ends = append(ends, cancel)
						channels = append(channels, subscribeTo(ctx, p))
					}
				}
				subscribe(tt.before)
				released := make(chan bool, 2)

				// Act.
				p.RetireWhenIdle(func() { released <- p.Retired() })
				subscribe(tt.after)
				for i := range tt.leave {
					ends[i]()
					// The channel closes only after the subscriber left.
					select {
					case <-channels[i]:
					case <-time.After(retireBound):
						t.Fatal("a cancelled subscription did not end")
					}
				}

				// Assert.
				if got := p.Retired(); got != tt.wantRetired {
					t.Fatalf("Retired() = %v, want %v", got, tt.wantRetired)
				}
				wantCalls := 0
				if tt.wantRetired {
					wantCalls = 1
				}
				if got := len(released); got != wantCalls {
					t.Fatalf("the owner was told %d times, want %d", got, wantCalls)
				}
				if tt.wantRetired && !<-released {
					t.Fatal("the owner was told before the publication had retired")
				}
			})
		}
	}
}

// TestARetiredPublicationHoldsAndServesNothing covers what is left of a
// publication once it retired.
func TestARetiredPublicationHoldsAndServesNothing(t *testing.T) {
	topic := &publish.Topic[int]{}
	topic.Publish(1)
	topic.RetireWhenIdle(func() {})
	events := &publish.Events[int]{}
	events.RetireWhenIdle(func() {})
	tests := []struct {
		name string
		p    publication
		// offer hands it a value after it retired.
		offer func()
	}{
		{"a retired topic", topic, func() { topic.Publish(2) }},
		{"a topic built retired", publish.NewRetired[int](), func() {}},
		{"retired events", events, func() {
			if got := events.Emit(2); got != 0 {
				t.Errorf("Emit reached %d subscribers, want none", got)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Act.
			tt.offer()
			value, open := <-subscribeTo(ctx, tt.p)

			// Assert.
			if open {
				t.Fatalf("a subscriber was handed %d, want a closed channel", value)
			}
			if topic, ok := tt.p.(*publish.Topic[int]); ok {
				if latest, has := topic.Latest(); has {
					t.Fatalf("Latest() = %d, want nothing kept", latest)
				}
			}
			if got := tt.p.Subscribers(); got != 0 {
				t.Fatalf("Subscribers() = %d, want 0", got)
			}
		})
	}
}

// TestRetiringTwicePanics: a second ask would release the owner's state twice.
func TestRetiringTwicePanics(t *testing.T) {
	tests := []struct {
		name string
		held bool
	}{
		{"once it has retired", false},
		{"while the first ask still waits", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			topic := &publish.Topic[int]{}
			if tt.held {
				topic.Subscribe(ctx)
			}
			topic.RetireWhenIdle(func() {})
			defer func() {
				// Assert.
				if recover() == nil {
					t.Fatal("a second RetireWhenIdle did not panic")
				}
			}()

			// Act.
			topic.RetireWhenIdle(func() {})
		})
	}
}
