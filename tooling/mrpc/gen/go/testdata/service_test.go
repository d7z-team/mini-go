package service_test

import (
	"context"
	"io"
	"reflect"
	"sync"
	"testing"

	"example/model"
	"example/service"

	"github.com/d7z-team/mini-go/rpc"
	"github.com/d7z-team/mini-go/rpc/router"
)

func TestImportedEnumBoundsAndUnknownValues(t *testing.T) {
	for _, n := range []int32{-2147483648, 37, 2147483647} {
		value, err := model.EncodeAPIState(model.APIState(n))
		if err != nil {
			t.Fatal(err)
		}
		got, err := model.DecodeAPIState(value)
		if err != nil || int32(got) != n {
			t.Fatalf("enum roundtrip: %v %v", got, err)
		}
	}
	for _, n := range []int64{-2147483649, 2147483648} {
		value, err := model.EncodeAPIState(model.APIState(0))
		if err != nil {
			t.Fatal(err)
		}
		value.Data = n
		if _, err := model.DecodeAPIState(value); err == nil {
			t.Fatal("enum overflow accepted")
		}
	}
}

type file struct {
	closed int
	state  model.APIState
}

func (f *file) State(context.Context) (model.APIState, error) { return f.state, nil }

func (f *file) Close(context.Context) error {
	f.closed++
	return nil
}

type handler struct{ file *file }

func (handler) Echo(_ context.Context, value model.APIRecord) (model.APIRecord, error) {
	return value, nil
}

func (h handler) Open(_ context.Context, state model.APIState) (model.APIFileHandler, error) {
	h.file.state = state
	return h.file, nil
}

func (handler) Use(ctx context.Context, value model.APIFileHandler) (model.APIState, error) {
	return value.State(ctx)
}

func (handler) Fail(context.Context, model.APIFileHandler) (model.APIFileHandler, model.APIFileHandler, model.APIState, error) {
	panic("fault injection must intercept Fail")
}

type malformedProvider struct {
	rpc.Provider
	fresh *file
}

func (p malformedProvider) BindRPC(ctx context.Context, request rpc.BindRequest) (rpc.ProviderLease, error) {
	lease, err := p.Provider.BindRPC(ctx, request)
	if err != nil {
		return nil, err
	}
	return malformedLease{lease, p.fresh}, nil
}

type malformedLease struct {
	rpc.ProviderLease
	fresh *file
}

func (p malformedLease) Invoke(ctx context.Context, method rpc.Method, arguments []rpc.Value) (*rpc.ProviderResult, error) {
	if method.Name != "Fail" {
		return p.ProviderLease.Invoke(ctx, method, arguments)
	}
	fresh, err := model.ExportAPIFile(ctx, p.fresh)
	if err != nil {
		return nil, err
	}
	return &rpc.ProviderResult{Values: []rpc.Value{arguments[0], fresh, {Type: "bool", Data: true}}}, nil
}

type messagePipe struct {
	incoming, outgoing chan []byte
	done               chan struct{}
	once               *sync.Once
}

func (p *messagePipe) Read(ctx context.Context) ([]byte, error) {
	select {
	case data := <-p.incoming:
		return data, nil
	case <-p.done:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *messagePipe) Write(ctx context.Context, data []byte) error {
	data = append([]byte(nil), data...)
	select {
	case p.outgoing <- data:
		return nil
	case <-p.done:
		return io.ErrClosedPipe
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *messagePipe) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

func TestImportedResourceLifecycle(t *testing.T) {
	ctx := t.Context()
	resource, fresh := &file{}, &file{}
	provider, err := service.NewServiceProvider(handler{resource})
	if err != nil {
		t.Fatal(err)
	}
	routes := router.New(router.Options{})
	defer routes.Shutdown(ctx)
	if _, err := routes.Register(malformedProvider{provider, fresh}, router.RegistrationOptions{}); err != nil {
		t.Fatal(err)
	}
	a, b, done, once := make(chan []byte, 16), make(chan []byte, 16), make(chan struct{}), new(sync.Once)
	left, err := rpc.OpenEndpoint(&messagePipe{a, b, done, once}, rpc.EndpointServices{Binder: routes}, rpc.EndpointOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	right, err := rpc.OpenEndpoint(&messagePipe{b, a, done, once}, rpc.EndpointServices{Binder: routes}, rpc.EndpointOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close()
	for index, binding := range []rpc.Binder{routes, left, right} {
		client, err := service.BindServiceClient(ctx, binding, rpc.BindOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		var absent *string
		want := model.APIRecord{
			Cells:  [][]string{nil, {}, {"\xff", ""}},
			Labels: &map[string]string{"raw": "\x00\x80"},
			Next:   &absent,
		}
		got, err := client.Echo(ctx, want)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("round trip: %#v, %v", got, err)
		}
		value, err := client.Open(ctx, model.APIState(1))
		if err != nil {
			t.Fatal(err)
		}
		state, err := value.State(ctx)
		if err != nil || state != 1 {
			t.Fatalf("resource call: %v %v", state, err)
		}
		state, err = client.Use(ctx, value)
		if err != nil || state != 1 {
			t.Fatalf("resource argument: %v %v", state, err)
		}
		previous, created, wrong, err := client.Fail(ctx, value)
		if err == nil || previous != nil || created != nil || wrong != 0 {
			t.Fatalf("partial results published: %v %v %v %v", previous, created, wrong, err)
		}
		if fresh.closed != index+1 {
			t.Fatalf("discarded resource close count: %d", fresh.closed)
		}
		if state, err := value.State(ctx); err != nil || state != 1 {
			t.Fatalf("discard released existing reference: %v %v", state, err)
		}
		other, err := service.BindServiceClient(ctx, binding, rpc.BindOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		if _, err := other.Use(ctx, value); err == nil {
			t.Fatal("foreign handle accepted")
		}
		copyValue := *value
		if err := value.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := copyValue.State(ctx); err == nil {
			t.Fatal("closed copy remained usable")
		}
		if err := copyValue.Close(ctx); err != nil || resource.closed != index+1 {
			t.Fatalf("close count: %d %v", resource.closed, err)
		}
	}
}
