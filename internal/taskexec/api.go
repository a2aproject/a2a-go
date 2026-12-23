// Copyright 2025 The A2A Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package taskexec

import (
	"context"
	"errors"
	"iter"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/eventpipe"
)

// ErrAgentInactivityTimeout is the cancellation cause set on the producer
// context when an agent fails to write any events to the event pipe within
// the configured inactivity timeout window. Callers can check for this
// condition with errors.Is.
var ErrAgentInactivityTimeout = errors.New("agent inactivity timeout")

// Manager provides an API for executing and canceling tasks.
type Manager interface {
	// Resubscribe is used to resubscribe to events of an active execution.
	Resubscribe(ctx context.Context, req *a2a.SubscribeToTaskRequest) (Subscription, error)
	// Execute requests an execution for handling a received message.
	Execute(ctx context.Context, req *a2a.SendMessageRequest) (Subscription, error)
	// Cancel requests a task cancelation.
	Cancel(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error)
	// SubscribeLive opens a task-lived subscription across executions until a terminal state or ctx is done.
	// With deliverInput, a request to a task with a running execution is delivered to it if live input is enabled.
	SubscribeLive(ctx context.Context, req *a2a.StreamRequest, deliverInput bool) (LiveSubscription, error)
}

// LiveSubscription represents a task-lived subscription bound to a single task across executions.
type LiveSubscription interface {
	Subscription
	// Submit starts a follow-up execution on the bound task without opening a second subscription.
	Submit(ctx context.Context, req *a2a.SendMessageRequest) error
}

// Subscription encapsulates the logic of subscribing to execution events.
type Subscription interface {
	// TaskID is ID of the task to which this subscription is related.
	TaskID() a2a.TaskID
	// Events returns a sequence of events. If error is returned the sequence is terminated.
	// This method can only be called once.
	Events(ctx context.Context) iter.Seq2[a2a.Event, error]
}

// Factory is used to setup task execution or cancelation context.
type Factory interface {
	// CreateExecutor is used to create initialized Executor and Processor for a Task execution which will run in separate goroutines.
	// The inbox receives the inputs recorded by the Processor and is nil if live input is off.
	CreateExecutor(context.Context, a2a.TaskID, *a2a.SendMessageRequest, *Inbox[*Input]) (Executor, Processor, Cleaner, error)

	// CreateCanceler is used to create initialized Canceler and Processor for a Task cancelation which will run in separate goroutines.
	CreateCanceler(context.Context, *a2a.CancelTaskRequest) (Canceler, Processor, Cleaner, error)
}

// Processor implementation handles events produced during AgentExecution.
type Processor interface {
	// Prelude returns events to process before the events of the pipe, or nil. They go before the events of the agent,
	// a concurrent cancelation and the inputs.
	Prelude() []a2a.Event

	// Process is called for each event produced by the started Execution. Called in a separate goroutine.
	Process(context.Context, a2a.Event) (*ProcessorResult, error)

	// ProcessError is called when an execution error is encountered to try recovering from it.
	// It is called with [eventpipe.ErrPipeClosed] when the execution finished without a terminal event.
	// If it returns a result, its ExecutionResult becomes the result of the execution, and if EventOverride is
	// set it is broadcast to subscribers. If an error can't be handled either a modified error or the original
	// error cause must be returned.
	ProcessError(context.Context, error) (*ProcessorResult, error)
}

// ProcessorResult is returned by processor after an event was handled successfuly.
type ProcessorResult struct {
	// ExecutionResult becomes the result of the execution if a non-nil value is returned.
	ExecutionResult a2a.SendMessageResult
	// ExecutionFailureCause can be returned by the processor to pass information about why the execution stopped to event producer.
	// It is set when ExecutionResult is not a direct consequence of executor-emitted event: for example, a malformed event was received and task was moved to failed state.
	// The cause will be accessible using context.Cause(ctx) in the executor code.
	ExecutionFailureCause error
	// TaskVersion is the version of the task after the event was processed.
	TaskVersion taskstore.TaskVersion
	// EventOverride can be returned by the processor to change which event gets emitted to subscribers.
	// This is useful when we failed to process a malformed event and moved the task to failed state.
	EventOverride a2a.Event
	// BroadcastEvents, when non-empty, are broadcast to subscribers in order instead of EventOverride/event.
	BroadcastEvents []*eventqueue.Message
}

// Executor implementation starts an agent execution.
type Executor interface {
	// Execute starts publishing events to the queue. Called in a separate goroutine.
	Execute(context.Context, eventpipe.Writer) error
}

// Canceler implementation sends a Task cancelation signal.
type Canceler interface {
	// Cancel attempts to cancel a Task.
	// Expected to produce a Task update event with canceled state.
	Cancel(context.Context, eventpipe.Writer) error
}

// Cleaner implementation can be used to run callbacks after execution or cancellation completes.
type Cleaner interface {
	// Cleanup is called after execution or cancellation with the final result.
	Cleanup(context.Context, a2a.SendMessageResult, error)
}

// PanicHandlerFn is a function that handles panics occurred during execution.
type PanicHandlerFn func(r any) error

// ContextCodec is used to propagate context information between processes.
type ContextCodec interface {
	// Encode encodes context information which will propagate through the work queue.
	Encode(context.Context) (map[string]any, error)
	// Decode is used to restore context which then gets passed to an agent execution.
	Decode(context.Context, map[string]any) (context.Context, error)
}
