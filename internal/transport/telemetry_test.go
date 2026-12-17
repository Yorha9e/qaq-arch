package transport

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type recordingGRPCObserver struct {
	calls    int
	method   string
	status   string
	duration time.Duration
}

func (o *recordingGRPCObserver) ObserveGRPC(method, statusCode string, duration time.Duration) {
	o.calls++
	o.method = method
	o.status = statusCode
	o.duration = duration
}

func TestUnaryServerTelemetryInterceptorRecordsFinalStatus(t *testing.T) {
	observer := &recordingGRPCObserver{}
	interceptor := UnaryServerTelemetryInterceptor(observer)
	info := &grpc.UnaryServerInfo{FullMethod: "/qaq.index.v1.IndexService/Search"}

	response, err := interceptor(context.Background(), "raw-query-token", info, func(context.Context, any) (any, error) {
		time.Sleep(time.Millisecond)
		return "response", nil
	})
	if err != nil || response != "response" {
		t.Fatalf("response=%v error=%v", response, err)
	}
	if observer.calls != 1 || observer.method != info.FullMethod || observer.status != codes.OK.String() {
		t.Fatalf("observer call = %+v", observer)
	}
	if observer.duration <= 0 {
		t.Fatalf("duration = %v, want positive", observer.duration)
	}

	wantErr := status.Error(codes.NotFound, "missing")
	_, err = interceptor(context.Background(), nil, info, func(context.Context, any) (any, error) {
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	if observer.calls != 2 || observer.status != codes.NotFound.String() {
		t.Fatalf("observer call after error = %+v", observer)
	}
}

func TestUnaryServerTelemetryInterceptorNilObserverPassesThrough(t *testing.T) {
	interceptor := UnaryServerTelemetryInterceptor(nil)
	wantErr := status.Error(codes.Internal, "failed")
	response, err := interceptor(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/test"}, func(context.Context, any) (any, error) {
		return "response", wantErr
	})
	if response != "response" || !errors.Is(err, wantErr) {
		t.Fatalf("response=%v error=%v", response, err)
	}
}
