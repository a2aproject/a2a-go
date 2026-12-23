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

package taskstore

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
)

type storedTask struct {
	task        *a2a.Task
	version     TaskVersion
	user        string
	lastUpdated time.Time
}

// Authenticator is a function that returns the name of the user who created the task.
type Authenticator func(context.Context) (string, error)

// InMemoryStoreConfig is a configuration for [InMemory] store.
type InMemoryStoreConfig struct {
	Authenticator Authenticator
	TimeProvider  func() time.Time
}

// InMemory is an implementation of [Store] which stores tasks in memory.
// This means that store contents do not survive server restarts.
type InMemory struct {
	mu    sync.RWMutex
	tasks map[a2a.TaskID]*storedTask

	config InMemoryStoreConfig
}

var (
	_ Store        = (*InMemory)(nil)
	_ BatchUpdater = (*InMemory)(nil)
)

// NewInMemory creates an empty [InMemory] store.
func NewInMemory(config *InMemoryStoreConfig) *InMemory {
	m := &InMemory{tasks: make(map[a2a.TaskID]*storedTask)}

	if config != nil {
		m.config = *config
	}

	if m.config.TimeProvider == nil {
		m.config.TimeProvider = func() time.Time {
			return time.Now()
		}
	}

	if m.config.Authenticator == nil {
		m.config.Authenticator = func(ctx context.Context) (string, error) {
			return "", nil
		}
	}

	return m
}

// Create implements [Store] interface.
func (s *InMemory) Create(ctx context.Context, task *a2a.Task) (TaskVersion, error) {
	if err := validateTask(task); err != nil {
		return TaskVersionMissing, err
	}

	userName, err := s.config.Authenticator(ctx)
	if err != nil {
		return TaskVersionMissing, fmt.Errorf("taskstore auth failed: %w", err)
	}

	taskCopy, err := utils.DeepCopy(task)
	if err != nil {
		return TaskVersionMissing, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if stored := s.tasks[task.ID]; stored != nil {
		return TaskVersionMissing, ErrTaskAlreadyExists
	}

	version := TaskVersion(1)
	s.tasks[task.ID] = &storedTask{
		task:        taskCopy,
		version:     version,
		user:        userName,
		lastUpdated: s.config.TimeProvider(),
	}
	return version, nil
}

// Update implements [Store] interface.
func (s *InMemory) Update(ctx context.Context, req *UpdateRequest) (TaskVersion, error) {
	versions, err := s.UpdateBatch(ctx, []*UpdateRequest{req})
	if err != nil {
		return TaskVersionMissing, err
	}
	return versions[0], nil
}

// UpdateBatch implements [BatchUpdater].
func (s *InMemory) UpdateBatch(ctx context.Context, updates []*UpdateRequest) ([]TaskVersion, error) {
	if len(updates) == 0 {
		return nil, nil
	}
	var taskID a2a.TaskID
	for i, req := range updates {
		if req == nil || req.Task == nil {
			return nil, fmt.Errorf("update task is required: %w", a2a.ErrInvalidParams)
		}
		if i == 0 {
			taskID = req.Task.ID
		} else if req.Task.ID != taskID {
			return nil, fmt.Errorf("batch updates must target the same task ID: %w", a2a.ErrInvalidParams)
		}
		if err := validateTask(req.Task); err != nil {
			return nil, err
		}
	}

	userName, err := s.config.Authenticator(ctx)
	if err != nil {
		return nil, fmt.Errorf("taskstore auth failed: %w", err)
	}

	taskCopy, err := utils.DeepCopy(updates[len(updates)-1].Task)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	stored := s.tasks[taskID]
	if stored == nil || stored.user != userName {
		return nil, a2a.ErrTaskNotFound
	}
	if prev := updates[0].PrevVersion; prev != TaskVersionMissing && stored.version != prev {
		return nil, ErrConcurrentModification
	}

	versions := make([]TaskVersion, len(updates))
	for i := range updates {
		versions[i] = stored.version + TaskVersion(i+1)
	}
	s.tasks[taskID] = &storedTask{
		task:        taskCopy,
		version:     versions[len(versions)-1],
		user:        stored.user,
		lastUpdated: s.config.TimeProvider(),
	}
	return versions, nil
}

// Get implements [Store] interface.
func (s *InMemory) Get(ctx context.Context, taskID a2a.TaskID) (*StoredTask, error) {
	s.mu.RLock()
	storedTask, ok := s.tasks[taskID]
	s.mu.RUnlock()

	if !ok {
		return nil, a2a.ErrTaskNotFound
	}

	// Mask ownership mismatch as ErrTaskNotFound per A2A spec §3.3.2
	userName, err := s.config.Authenticator(ctx)
	if err != nil {
		return nil, fmt.Errorf("taskstore auth failed: %w", err)
	}
	if storedTask.user != userName {
		return nil, a2a.ErrTaskNotFound
	}

	task, err := utils.DeepCopy(storedTask.task)
	if err != nil {
		return nil, fmt.Errorf("task copy failed: %w", err)
	}

	return &StoredTask{Task: task, Version: storedTask.version, User: storedTask.user}, nil
}

// List implements [Store] interface.
func (s *InMemory) List(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	const defaultPageSize = 50
	userName, err := s.config.Authenticator(ctx)
	if userName == "" || err != nil {
		return nil, a2a.ErrUnauthenticated
	}

	pageSize := req.PageSize
	if pageSize == 0 {
		pageSize = defaultPageSize
	} else if pageSize < 1 || pageSize > 100 {
		return nil, fmt.Errorf("page size must be between 1 and 100 inclusive, got %d: %w", pageSize, a2a.ErrInvalidRequest)
	}
	s.mu.RLock()
	filteredTasks := filterTasks(s.tasks, userName, req)
	s.mu.RUnlock()

	totalSize := len(filteredTasks)
	slices.SortFunc(filteredTasks, func(a, b *storedTask) int {
		if timeCmp := b.lastUpdated.Compare(a.lastUpdated); timeCmp != 0 {
			return timeCmp
		}
		return strings.Compare(string(b.task.ID), string(a.task.ID))
	})

	tasksPage, nextPageToken, err := applyPagination(filteredTasks, pageSize, req)
	if err != nil {
		return nil, err
	}

	listTasksResult, err := toListTasksResult(tasksPage, req)
	if err != nil {
		return nil, err
	}

	return &a2a.ListTasksResponse{
		Tasks:         listTasksResult,
		TotalSize:     totalSize,
		PageSize:      pageSize,
		NextPageToken: nextPageToken,
	}, nil
}

func filterTasks(tasks map[a2a.TaskID]*storedTask, userName string, req *a2a.ListTasksRequest) []*storedTask {
	var filteredTasks []*storedTask
	for _, storedTask := range tasks {
		if storedTask.user != userName {
			continue
		}
		if req.ContextID != "" && storedTask.task.ContextID != req.ContextID {
			continue
		}
		if req.Status != a2a.TaskStateUnspecified && storedTask.task.Status.State != req.Status {
			continue
		}
		if req.StatusTimestampAfter != nil && storedTask.task.Status.Timestamp != nil {
			if storedTask.task.Status.Timestamp.Before(*req.StatusTimestampAfter) {
				continue
			}
		}

		filteredTasks = append(filteredTasks, storedTask)
	}
	return filteredTasks
}

func applyPagination(filteredTasks []*storedTask, pageSize int, req *a2a.ListTasksRequest) ([]*storedTask, string, error) {
	var cursorTime time.Time
	var cursorTaskID a2a.TaskID
	var err error

	var tasksPage []*storedTask
	if req.PageToken != "" {
		cursorTime, cursorTaskID, err = decodePageToken(req.PageToken)
		if err != nil {
			return nil, "", err
		}
		pageStartIndex := sort.Search(len(filteredTasks), func(i int) bool {
			task := filteredTasks[i]

			timeCmp := task.lastUpdated.Compare(cursorTime)
			if timeCmp < 0 {
				return true
			}
			if timeCmp > 0 {
				return false
			}
			return strings.Compare(string(task.task.ID), string(cursorTaskID)) < 0
		})
		tasksPage = filteredTasks[pageStartIndex:]
	} else {
		tasksPage = filteredTasks
	}

	var nextPageToken string
	if pageSize >= len(tasksPage) {
		pageSize = len(tasksPage)
	} else {
		lastElement := tasksPage[pageSize-1]
		nextPageToken = encodePageToken(lastElement.lastUpdated, lastElement.task.ID)
	}
	tasksPage = tasksPage[:pageSize]
	return tasksPage, nextPageToken, nil
}

func toListTasksResult(tasks []*storedTask, req *a2a.ListTasksRequest) ([]*a2a.Task, error) {
	var result []*a2a.Task
	const defaultMaxHistoryLength = 100
	for _, storedTask := range tasks {
		taskCopy, err := utils.DeepCopy(storedTask.task)
		if err != nil {
			return nil, err
		}
		historyLength := defaultMaxHistoryLength
		if req.HistoryLength != nil {
			historyLength = *req.HistoryLength
		}
		if historyLength <= 0 {
			taskCopy.History = []*a2a.Message{}
		} else if len(taskCopy.History) > historyLength {
			taskCopy.History = taskCopy.History[len(taskCopy.History)-historyLength:]
		}
		if !req.IncludeArtifacts {
			taskCopy.Artifacts = nil
		}

		result = append(result, taskCopy)
	}
	return result, nil
}

func encodePageToken(updatedTime time.Time, taskID a2a.TaskID) string {
	timeStrNano := updatedTime.Format(time.RFC3339Nano)
	return base64.URLEncoding.EncodeToString(fmt.Appendf(nil, "%s_%s", timeStrNano, taskID))
}

func decodePageToken(nextPageToken string) (time.Time, a2a.TaskID, error) {
	decoded, err := base64.URLEncoding.DecodeString(nextPageToken)
	if err != nil {
		return time.Time{}, "", a2a.ErrParseError
	}

	parts := strings.SplitN(string(decoded), "_", 2)
	if len(parts) != 2 {
		return time.Time{}, "", a2a.ErrParseError
	}

	taskID := a2a.TaskID(parts[1])

	updatedTime, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", a2a.ErrParseError
	}

	return updatedTime, taskID, nil
}
