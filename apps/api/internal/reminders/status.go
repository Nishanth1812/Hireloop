package reminders

import (
	"context"
	"fmt"
	"strings"
)

// TaskStatus is the public, privacy-limited reminder state for one task job.
// It deliberately excludes scheduling timestamps, worker leases, and provider data.
type TaskStatus struct {
	Timing         ReminderTiming `json:"timing"`
	State          string         `json:"state"`
	SuppressReason string         `json:"suppress_reason,omitempty"`
}

// ListStatusForTasks reads statuses only for the verified owner and task page.
func (s *Store) ListStatusForTasks(ctx context.Context, userID string, taskIDs []string) (map[string][]TaskStatus, error) {
	result := make(map[string][]TaskStatus, len(taskIDs))
	if len(taskIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(taskIDs)+1)
	args = append(args, userID)
	placeholders := make([]string, 0, len(taskIDs))
	for _, id := range taskIDs {
		if _, exists := result[id]; exists {
			continue
		}
		result[id] = []TaskStatus{}
		args = append(args, id)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}
	if len(placeholders) == 0 {
		return result, nil
	}
	query := `SELECT task_id::text, reminder_timing, delivery_state, suppress_reason
		FROM reminder_jobs
		WHERE user_id = $1 AND task_id IN (` + strings.Join(placeholders, ",") + `)
		ORDER BY task_id, reminder_timing`
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var taskID string
		var status TaskStatus
		var reason *string
		if err := rows.Scan(&taskID, &status.Timing, &status.State, &reason); err != nil {
			return nil, err
		}
		if reason != nil {
			status.SuppressReason = *reason
		}
		if _, requested := result[taskID]; requested {
			result[taskID] = append(result[taskID], status)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
