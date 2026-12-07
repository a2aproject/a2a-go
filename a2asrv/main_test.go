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
	"net/http"
	"sync"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"go.uber.org/goleak"
)

// hiddenCloseIdleTransport hides the CloseIdleConnections method of a transport.
type hiddenCloseIdleTransport struct{ base http.RoundTripper }

func (t hiddenCloseIdleTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(r)
}

func newCleanableQueueManager(t *testing.T) eventqueue.Manager {
	t.Helper()
	qm := testutil.NewTestQueueManager()
	var mu sync.Mutex
	var taskIDs []a2a.TaskID
	track := func(id a2a.TaskID) {
		mu.Lock()
		taskIDs = append(taskIDs, id)
		mu.Unlock()
	}
	qm.CreateWriterFunc = func(ctx context.Context, taskID a2a.TaskID) (eventqueue.Writer, error) {
		track(taskID)
		return qm.Manager.CreateWriter(ctx, taskID)
	}
	qm.CreateReaderFunc = func(ctx context.Context, taskID a2a.TaskID) (eventqueue.Reader, error) {
		track(taskID)
		return qm.Manager.CreateReader(ctx, taskID)
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, id := range taskIDs {
			if err := qm.Destroy(context.Background(), id); err != nil {
				t.Errorf("QueueManager.Destroy(%q) error = %v", id, err)
			}
		}
	})
	return qm
}

// TestMain keeps httptest.Server.Close, which closes the idle connections of
// http.DefaultTransport, from breaking requests that parallel tests are making
// over it at the same time, like push notifications of push.HTTPPushSender
// with AllowPrivateNetworks.
func TestMain(m *testing.M) {
	http.DefaultTransport = hiddenCloseIdleTransport{base: http.DefaultTransport}
	goleak.VerifyTestMain(m)
}
