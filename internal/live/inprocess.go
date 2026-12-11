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

package live

// InProcess is the parameter of the marker method of work queues which run the handler in the process which writes the
// work and take a lease of the task for each execution in this process. Only the SDK can implement the method, because
// the type is internal.
type InProcess struct{}

// RoutedInput is the parameter of the marker method of work queues which route live input to the process which runs
// the execution of the task. Only the SDK can implement the method, because the type is internal.
type RoutedInput struct{}
