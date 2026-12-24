package server

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/shim-store/internal/db"
)

// rpcSecondsName is how long the store took to answer each request, by `rpc`
// (its method, on either face) and `outcome`. Its count is the requests.
const rpcSecondsName = "zettel_store_rpc_seconds"

// The outcomes that are not a refusal. Every other outcome is the refusal's own
// arm, the answer the caller received.
const (
	// outcomeOK is an answer: a success, a not-found answer (which is an answer
	// and not a refusal), or a watch whose replay was served.
	outcomeOK = "ok"
	// outcomeCanceled is a request whose caller went away, or whose deadline
	// passed, before it was answered. The database did not fail.
	outcomeCanceled = "canceled"
	// outcomeUnavailable is a wait the store's own shutdown ended.
	outcomeUnavailable = "unavailable"
	// outcomeSendFailed is a watch whose replay could not be delivered though
	// its caller had not gone away.
	outcomeSendFailed = "send_failed"
)

// rpcOutcomes is the closed set of outcomes a method can end with. Its refusals
// are read off the contract: the arms its failure declares, so an arm the store
// begins to answer already has its series. A watch declares no failure; it ends
// its stream with a refusal, whose class names the outcome.
func rpcOutcomes(method protoreflect.MethodDescriptor) []string {
	outcomes := []string{outcomeOK, outcomeCanceled, outcomeUnavailable, outcomeSendFailed}
	if method.IsStreamingServer() {
		for class := range refusalClassCount {
			outcomes = append(outcomes, class.armName())
		}
		return outcomes
	}
	failure := method.Output().Fields().ByName("failure")
	if failure == nil || failure.Message() == nil || failure.Message().Oneofs().ByName("kind") == nil {
		panic(fmt.Sprintf("shim-store server: %s answers no failure with a kind oneof, so its refusals have no outcomes", method.FullName()))
	}
	kinds := failure.Message().Oneofs().ByName("kind").Fields()
	for i := range kinds.Len() {
		outcomes = append(outcomes, string(kinds.Get(i).Name()))
	}
	return outcomes
}

// rpcSeries is one method's histogram of one outcome.
type rpcSeries struct {
	seconds prometheus.Histogram
	// seen says the pair has happened, so a scrape serves only those: most
	// pairs never do.
	seen atomic.Bool
}

// rpcMetrics times one face's requests. It is the face's Connect interceptor,
// so no handler can be added untimed, and the collector of its series.
//
// EVERY SERIES EXISTS BEFORE THE FIRST REQUEST, in maps nothing writes again,
// so recording takes no lock.
type rpcMetrics struct {
	// methods is each procedure's series by outcome.
	methods map[string]map[string]*rpcSeries
	now     func() time.Time
}

var (
	_ connect.Interceptor  = (*rpcMetrics)(nil)
	_ prometheus.Collector = (*rpcMetrics)(nil)
)

// newRPCMetrics makes the series of every method the services declare.
func newRPCMetrics(service protoreflect.ServiceDescriptor) *rpcMetrics {
	m := &rpcMetrics{methods: map[string]map[string]*rpcSeries{}, now: time.Now}
	methods := service.Methods()
	for i := range methods.Len() {
		method := string(methods.Get(i).Name())
		byOutcome := map[string]*rpcSeries{}
		for _, outcome := range rpcOutcomes(methods.Get(i)) {
			byOutcome[outcome] = &rpcSeries{seconds: prometheus.NewHistogram(prometheus.HistogramOpts{
				Name:        rpcSecondsName,
				Help:        "How long the store took to answer each request, by rpc and outcome; a watch is timed to the end of its replay.",
				Buckets:     db.LatencyBuckets,
				ConstLabels: prometheus.Labels{"rpc": method, "outcome": outcome},
			})}
		}
		m.methods[fmt.Sprintf("/%s/%s", service.FullName(), method)] = byOutcome
	}
	return m
}

// Describe implements prometheus.Collector.
func (m *rpcMetrics) Describe(ch chan<- *prometheus.Desc) {
	for _, byOutcome := range m.methods {
		for _, s := range byOutcome {
			s.seconds.Describe(ch)
		}
	}
}

// Collect implements prometheus.Collector.
func (m *rpcMetrics) Collect(ch chan<- prometheus.Metric) {
	for _, byOutcome := range m.methods {
		for _, s := range byOutcome {
			if s.seen.Load() {
				s.seconds.Collect(ch)
			}
		}
	}
}

// observe records one request of a procedure.
func (m *rpcMetrics) observe(procedure, outcome string, took time.Duration) {
	s, ok := m.methods[procedure][outcome]
	if !ok {
		panic(fmt.Sprintf("shim-store server: no metric series is declared for %s ending %q", procedure, outcome))
	}
	s.seconds.Observe(took.Seconds())
	s.seen.Store(true)
}

// requestTimer times one request. Only the request's own goroutine uses it.
type requestTimer struct {
	record func(outcome string)
	// received says the request was decoded, so there is one to count.
	received bool
	// served says a watch's replay was delivered and recorded.
	served bool
	// abandoned says a statement ended because the caller went away
	// (storeFailure), which the answer itself calls a storage failure.
	abandoned bool
}

// requestTimerKey addresses the requestTimer on a request's context.
type requestTimerKey struct{}

// timerOf is the timer of the request whose context this is.
func timerOf(ctx context.Context) *requestTimer {
	timer, ok := ctx.Value(requestTimerKey{}).(*requestTimer)
	if !ok {
		panic("shim-store server: a request is being served outside its face's rpc timing")
	}
	return timer
}

// begin starts timing a request of a procedure and puts its timer on the
// context.
func (m *rpcMetrics) begin(ctx context.Context, procedure string) (context.Context, *requestTimer) {
	started := m.now()
	timer := &requestTimer{record: func(outcome string) { m.observe(procedure, outcome, m.now().Sub(started)) }}
	return context.WithValue(ctx, requestTimerKey{}, timer), timer
}

// WrapUnary implements connect.Interceptor: a unary request is timed from its
// arrival, decoded, to its handler's return.
func (m *rpcMetrics) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		ctx, timer := m.begin(ctx, req.Spec().Procedure)
		resp, err := next(ctx, req)
		timer.record(timer.unaryOutcome(ctx, resp, err))
		return resp, err
	}
}

// WrapStreamingClient implements connect.Interceptor; the store calls nobody.
func (m *rpcMetrics) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

// watchConn notes that its watch's request was decoded. Connect decodes a
// watch's request inside the handler it hands the interceptor, and a unary
// one's before it, so this is what leaves an undecodable request of either kind
// uncounted.
type watchConn struct {
	connect.StreamingHandlerConn
	timer *requestTimer
}

func (c watchConn) Receive(msg any) error {
	err := c.StreamingHandlerConn.Receive(msg)
	if err == nil {
		c.timer.received = true
	}
	return err
}

// WrapStreamingHandler implements connect.Interceptor: a watch is timed from
// its open to the end of its replay (replayServed), or to its handler's return
// when that comes first: a refusal, or a run whose replay was all of it. The
// tail that follows a replay is its caller's reading and is never timed.
func (m *rpcMetrics) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		ctx, timer := m.begin(ctx, conn.Spec().Procedure)
		err := next(ctx, watchConn{conn, timer})
		if timer.received && !timer.served {
			timer.record(timer.endOutcome(ctx, err))
		}
		return err
	}
}

// replayServed ends the timing of the watch whose context this is: its replay
// is delivered and its tail begins. openStream calls it, as the one step every
// watch takes between the two.
func replayServed(ctx context.Context) {
	timer := timerOf(ctx)
	timer.served = true
	timer.record(timer.endOutcome(ctx, nil))
}

// unaryOutcome is how a unary request ended, read off the answer the caller
// receives: every response is a `result` oneof whose `failure` arm holds a
// `kind` oneof, whose arm is the outcome.
func (t *requestTimer) unaryOutcome(ctx context.Context, resp connect.AnyResponse, err error) string {
	if err != nil {
		return t.endOutcome(ctx, err)
	}
	answer := resp.Any().(proto.Message).ProtoReflect()
	arm := setArm(answer, "result")
	if arm.Name() != "failure" {
		return outcomeOK
	}
	return t.refusalOutcome(string(setArm(answer.Get(arm).Message(), "kind").Name()))
}

// setArm is the arm a message's oneof holds. The handlers build every answer,
// so one that holds none is a bug here.
func setArm(m protoreflect.Message, oneof protoreflect.Name) protoreflect.FieldDescriptor {
	arm := m.WhichOneof(m.Descriptor().Oneofs().ByName(oneof))
	if arm == nil {
		panic(fmt.Sprintf("shim-store server: %s answers with no %s arm", m.Descriptor().FullName(), oneof))
	}
	return arm
}

// refusalOutcome is a refusal's arm as an outcome, but for a storage failure
// that is the caller's own going away.
func (t *requestTimer) refusalOutcome(arm string) string {
	if t.abandoned && arm == classStorage.armName() {
		return outcomeCanceled
	}
	return arm
}

// endOutcome is how a request that answered with no message ended: a watch, or
// a unary wait ended at the transport.
func (t *requestTimer) endOutcome(ctx context.Context, err error) string {
	var ref *refusal
	switch {
	case errors.As(err, &ref):
		return t.refusalOutcome(ref.class.armName())
	case ctx.Err() != nil:
		return outcomeCanceled
	case err == nil:
		return outcomeOK
	case connect.CodeOf(err) == connect.CodeUnavailable:
		return outcomeUnavailable
	default:
		return outcomeSendFailed
	}
}
