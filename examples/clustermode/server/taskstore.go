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

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/google/uuid"
)

type dbTaskStore struct {
	db      *sql.DB
	version a2a.ProtocolVersion
}

func newDBTaskStore(db *sql.DB, version a2a.ProtocolVersion) *dbTaskStore {
	return &dbTaskStore{db: db, version: version}
}

var _ taskstore.Store = (*dbTaskStore)(nil)

func (s *dbTaskStore) Create(ctx context.Context, task *a2a.Task) (taskstore.TaskVersion, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	defer rollbackTx(ctx, tx)

	newVersion := time.Now().UnixNano()

	taskJSON, err := json.Marshal(task)
	if err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("failed to marshal task: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
			INSERT INTO task (id, state, last_updated, task_json, protocol_version)
			VALUES (?, ?, ?, ?, ?)
		`, task.ID, task.Status.State, newVersion, string(taskJSON), s.version)

	if err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("failed to insert task: %w", err)
	}

	if err := s.insertEvent(ctx, tx, task.ID, taskstore.TaskVersion(newVersion), task); err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("failed to insert event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return taskstore.TaskVersionMissing, err
	}

	return taskstore.TaskVersion(newVersion), nil
}

func (s *dbTaskStore) Update(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	defer rollbackTx(ctx, tx)

	task, prevVersion := req.Task, req.PrevVersion
	newVersion := time.Now().UnixNano()
	taskJSON, err := json.Marshal(task)
	if err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("failed to marshal task: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
			UPDATE task SET
				state = ?,
				last_updated = ?,
				task_json = ?
			WHERE id = ? AND last_updated = ?
		`, task.Status.State, newVersion, string(taskJSON), task.ID, int64(prevVersion))

	if err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("failed to update task: %w", err)
	}

	rows, err := res.RowsAffected()
	if err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("failed to get rows affected: %w", err)
	}
	if rows == 0 {
		return taskstore.TaskVersionMissing, fmt.Errorf("optimistic concurrency failure: task updated by another transaction: %w", taskstore.ErrConcurrentModification)
	}

	if err := s.insertEvent(ctx, tx, task.ID, taskstore.TaskVersion(newVersion), req.Event); err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("failed to insert event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return taskstore.TaskVersionMissing, err
	}

	return taskstore.TaskVersion(newVersion), nil
}

func (s *dbTaskStore) insertEvent(ctx context.Context, tx *sql.Tx, taskID a2a.TaskID, version taskstore.TaskVersion, event a2a.Event) error {
	eventJSON, err := json.Marshal(&eventqueue.Message{
		Event:       event,
		TaskVersion: version,
		Protocol:    s.version,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal event: %w", err)
	}

	eventID, eventType := uuid.Must(uuid.NewV7()).String(), getEventType(event)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO task_event (id, task_id, type, task_version, event_json)
		VALUES (?, ?, ?, ?, ?)
	`, eventID, taskID, eventType, version, string(eventJSON))
	if err != nil {
		return fmt.Errorf("failed to insert event: %w", err)
	}

	return nil
}

func (s *dbTaskStore) Get(ctx context.Context, taskID a2a.TaskID) (*taskstore.StoredTask, error) {
	var taskJSON string
	var version int64
	err := s.db.QueryRowContext(ctx, "SELECT task_json, last_updated FROM task WHERE id = ?", taskID).Scan(&taskJSON, &version)
	if err == sql.ErrNoRows {
		return nil, a2a.ErrTaskNotFound
	}
	if err != nil {
		return nil, err
	}

	var task a2a.Task
	if err := json.Unmarshal([]byte(taskJSON), &task); err != nil {
		return nil, fmt.Errorf("failed to unmarshal task: %w", err)
	}

	return &taskstore.StoredTask{
		Task:    &task,
		Version: taskstore.TaskVersion(version),
	}, nil
}

func (s *dbTaskStore) List(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	return nil, fmt.Errorf("not implemented")
}

func getEventType(e a2a.Event) string {
	switch e.(type) {
	case *a2a.Message:
		return "message"
	case *a2a.Task:
		return "task"
	case *a2a.TaskStatusUpdateEvent:
		return "status-update"
	case *a2a.TaskArtifactUpdateEvent:
		return "artifact-update"
	case *a2a.TaskMessageUpdateEvent:
		return "message-update"
	default:
		return "unknown"
	}
}
