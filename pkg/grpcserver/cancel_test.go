package grpcserver

import (
	"context"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/agentanycast/agentanycast-node/internal/a2a"
	pb "github.com/agentanycast/agentanycast-proto/gen/go/agentanycast/v1"
)

func TestCancellationAndCompletionAgreeWithOriginator(t *testing.T) {
	client, srv, cleanup := testSetup(t)
	defer cleanup()
	srv.router.Close()
	wire := make(chan []byte, 32)
	srv.router = a2a.NewRouter(srv.engine, testLogger(), func(_ context.Context, _ peer.ID, data []byte) error {
		wire <- data
		return nil
	}, nil, nil)
	defer srv.router.Close()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()

	for _, order := range []string{"complete-first", "cancel-first", "concurrent"} {
		task := srv.engine.CreateTask("ctx", "diagnose", srv.host.ID().String())
		if err := srv.engine.TransitionTask(ctx, task.ID, a2a.StatusWorking); err != nil {
			t.Fatal(err)
		}
		complete := func() error {
			_, err := client.CompleteTask(ctx, &pb.CompleteTaskRequest{
				TaskId: task.ID, Artifacts: []*pb.Artifact{{Name: "result"}},
			})
			return err
		}
		cancel := func() error {
			_, err := client.CancelTask(ctx, &pb.CancelTaskRequest{TaskId: task.ID})
			return err
		}
		var completion, cancellation error
		switch order {
		case "complete-first":
			completion, cancellation = complete(), cancel()
		case "cancel-first":
			cancellation, completion = cancel(), complete()
		case "concurrent":
			done := make(chan error, 1)
			go func() { done <- complete() }()
			cancellation = cancel()
			completion = <-done
		}
		if (completion == nil) == (cancellation == nil) {
			t.Fatalf("%s: completion=%v cancellation=%v", order, completion, cancellation)
		}
		response, err := client.GetTask(ctx, &pb.GetTaskRequest{TaskId: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		var envelope pb.A2AEnvelope
		select {
		case data := <-wire:
			if err := proto.Unmarshal(data, &envelope); err != nil {
				t.Fatal(err)
			}
			srv.router.AckTracker().Acknowledge(envelope.EnvelopeId)
		case <-ctx.Done():
			t.Fatal("missing originator update")
		}
		if completion == nil {
			result := envelope.GetTaskComplete()
			if status.Code(cancellation) != codes.FailedPrecondition ||
				response.Task.Status != pb.TaskStatus_TASK_STATUS_COMPLETED ||
				result.GetTaskId() != task.ID || len(result.Artifacts) != 1 ||
				len(response.Task.Artifacts) != 1 || !proto.Equal(result.Artifacts[0], response.Task.Artifacts[0]) {
				t.Fatalf("%s: completion disagrees with local query or notification", order)
			}
		} else {
			update := envelope.GetTaskStatusUpdate()
			if status.Code(completion) != codes.FailedPrecondition ||
				response.Task.Status != pb.TaskStatus_TASK_STATUS_CANCELED ||
				update.GetTaskId() != task.ID || update.Status != response.Task.Status ||
				len(response.Task.Artifacts) != 0 {
				t.Fatalf("%s: cancellation disagrees with local query or notification", order)
			}
		}
	}
}
