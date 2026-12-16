// Copyright 2026 The A2A Authors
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

package a2asrv

import (
	"context"
	"iter"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/taskexec"
)

// ErrInputArrived is the cause of a context returned by [ClientInputs.CancelOnInput] which was canceled because an
// input was queued.
var ErrInputArrived = taskexec.ErrInputArrived

// WithLiveInput declares that the [AgentExecutor] reads [ExecutorContext.Inputs]. A request sent on a live stream
// while an execution of the task is running is then recorded on the task and delivered to the execution, instead of
// being rejected as unavailable. SendMessage and SendStreamingMessage requests are delivered the same way and fail
// only when the request is rejected (generation mismatch, terminal task). SendMessage with returnImmediately returns
// the stored task right away, so a rejection found later is only logged. In cluster mode it requires a
// [workqueue.Queue] that supports live input routing.
//
// Input which the agent did not read starts the next execution, unless the task ended, the execution failed or the
// task is being canceled: the first one becomes its [ExecutorContext.Message] and the rest are queued in its Inputs.
// An execution should still end on an interrupted state, such as [a2a.TaskStateInputRequired], because other methods
// wait for it to end. A blocking SendMessage returns on an interrupted state reported after its input was recorded,
// even if the agent has not read the input yet. Closing the uplink of a live stream ends only its input: the stream
// still ends at a terminal state, a Message reply, an error or a client cancel.
func WithLiveInput() RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.liveInput = true
	}
}

// ClientInput is a client request accepted while an execution is running.
type ClientInput struct {
	// Message is the message of the request.
	Message *a2a.Message
	// Metadata of the request.
	Metadata map[string]any
	// Generation is the task generation after the message was recorded.
	Generation a2a.TaskGeneration
	// User of the live stream which sent the input. It can differ from [ExecutorContext.User].
	User *User
	// ServiceParams of the live stream which sent the input.
	ServiceParams *ServiceParams
	// AcceptedOutputModes of the request.
	AcceptedOutputModes []string
}

// ClientInputs is the inbox of the client input accepted while an execution is running.
type ClientInputs interface {
	// Pending removes and returns the queued inputs without waiting.
	Pending() []*ClientInput
	// All removes and yields inputs as they are queued. It ends when ctx is done and no input is queued.
	All(ctx context.Context) iter.Seq[*ClientInput]
	// CancelOnInput returns a context canceled with the [ErrInputArrived] cause once an input is queued, or right away
	// if one is queued already. The input stays queued.
	CancelOnInput(ctx context.Context) (context.Context, context.CancelFunc)
}

// NewClientInputPipe returns an in-memory inbox and a function which queues an input. It can be used to feed input
// to an [AgentExecutor] in tests.
func NewClientInputPipe() (func(*ClientInput), ClientInputs) {
	inbox := taskexec.NewInbox[*ClientInput]()
	return inbox.Write, inbox
}

// executionInputs is the inbox of an execution. Its items stay in the SDK inbox until they are read, so that the inputs
// which are not read start the next execution.
type executionInputs struct {
	*taskexec.Inbox[*taskexec.Input]
}

var _ ClientInputs = executionInputs{}

func (in executionInputs) Pending() []*ClientInput {
	var inputs []*ClientInput
	for _, input := range in.Inbox.Pending() {
		inputs = append(inputs, newClientInput(input))
	}
	return inputs
}

func (in executionInputs) All(ctx context.Context) iter.Seq[*ClientInput] {
	return func(yield func(*ClientInput) bool) {
		for input := range in.Inbox.All(ctx) {
			if !yield(newClientInput(input)) {
				return
			}
		}
	}
}

func newClientInput(in *taskexec.Input) *ClientInput {
	input := &ClientInput{
		Message:             in.Request.Message,
		Metadata:            in.Request.Metadata,
		Generation:          in.Generation,
		AcceptedOutputModes: acceptedOutputModes(in.Request),
	}
	if callCtx, ok := CallContextFrom(in.Ctx); ok {
		input.User, input.ServiceParams = callCtx.User, callCtx.ServiceParams()
	}
	return input
}

// noInputs is the inbox of executions without live input. It is closed, so All returns right away.
var noInputs = func() ClientInputs {
	inbox := taskexec.NewInbox[*ClientInput]()
	inbox.Close()
	return inbox
}()
