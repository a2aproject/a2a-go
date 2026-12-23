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

package a2aplugin

import (
	"context"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
)

func (p *serverPlugin) WrapTaskStore(next taskstore.Store) taskstore.Store {
	if p.hooks.BeforeTaskWrite != nil || p.hooks.AfterTaskWrite != nil {
		h := &hookStore{Store: next, hooks: p.hooks}
		if bu, ok := next.(taskstore.BatchUpdater); ok {
			next = &batchHookStore{hookStore: h, batch: bu}
		} else {
			next = h
		}
	}
	if p.hooks.WrapTaskStore != nil {
		next = p.hooks.WrapTaskStore(next)
	}
	return next
}

type batchHookStore struct {
	*hookStore
	batch taskstore.BatchUpdater
}

func (s *batchHookStore) UpdateBatch(ctx context.Context, updates []*taskstore.UpdateRequest) ([]taskstore.TaskVersion, error) {
	if len(updates) == 0 {
		return s.batch.UpdateBatch(ctx, updates)
	}
	writes := make([]TaskWrite, len(updates))
	ctxs := make([]context.Context, len(updates))
	hookCtx := ctx
	for i, req := range updates {
		writes[i] = TaskWrite{Task: req.Task, Event: req.Event, PrevTask: req.PrevTask}
		var err error
		hookCtx, err = s.before(hookCtx, writes[i])
		if err != nil {
			for j := i - 1; j >= 0; j-- {
				s.after(ctxs[j], writes[j], err)
			}
			return nil, err
		}
		ctxs[i] = hookCtx
	}
	versions, err := s.batch.UpdateBatch(hookCtx, updates)
	for i := len(updates) - 1; i >= 0; i-- {
		s.after(ctxs[i], writes[i], err)
	}
	return versions, err
}

type hookStore struct {
	taskstore.Store
	hooks ServerHooks
}

func (s *hookStore) Create(ctx context.Context, task *a2a.Task) (taskstore.TaskVersion, error) {
	write := TaskWrite{Task: task}
	hookCtx, err := s.before(ctx, write)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	version, err := s.Store.Create(hookCtx, task)
	s.after(hookCtx, write, err)
	return version, err
}

func (s *hookStore) Update(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
	write := TaskWrite{Task: req.Task, Event: req.Event, PrevTask: req.PrevTask}
	hookCtx, err := s.before(ctx, write)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	version, err := s.Store.Update(hookCtx, req)
	s.after(hookCtx, write, err)
	return version, err
}

func (s *hookStore) GetView(ctx context.Context, taskID a2a.TaskID, view a2a.TaskView) (*taskstore.StoredTask, error) {
	return taskstore.GetView(ctx, s.Store, taskID, view)
}

func (s *hookStore) before(ctx context.Context, write TaskWrite) (context.Context, error) {
	if s.hooks.BeforeTaskWrite == nil {
		return ctx, nil
	}
	hookCtx, err := s.hooks.BeforeTaskWrite(ctx, write)
	ctx = hookContext(ctx, hookCtx)
	if err != nil {
		s.after(ctx, write, err)
		return ctx, err
	}
	return ctx, nil
}

func (s *hookStore) after(ctx context.Context, write TaskWrite, err error) {
	if s.hooks.AfterTaskWrite != nil {
		s.hooks.AfterTaskWrite(ctx, write, err)
	}
}
