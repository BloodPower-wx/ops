package ops

import (
	"encoding/json"
	"fmt"
	"time"
)

// SaveJob commits a bounded snapshot and prunes completed history atomically.
func (r *Repository) SaveJob(job Job) error {
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("encode job: %w", err)
	}
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO jobs(id, status, created_at, snapshot) VALUES(?, ?, ?, ?)
 ON CONFLICT(id) DO UPDATE SET status=excluded.status, snapshot=excluded.snapshot`, job.ID, job.Status, job.CreatedAt.UnixNano(), string(data)); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM jobs WHERE id IN (
 SELECT id FROM jobs WHERE status IN ('succeeded', 'failed') ORDER BY created_at DESC, id DESC LIMIT -1 OFFSET 50)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Repository) LoadJobs() ([]Job, error) {
	rows, err := r.db.Query(`SELECT snapshot FROM jobs ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := make([]Job, 0)
	for rows.Next() {
		var data string
		var job Job
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &job); err != nil {
			return nil, fmt.Errorf("decode job: %w", err)
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// NewPersistentManager reconciles unfinished snapshots before accepting new work.
func NewPersistentManager(inventory Config, runner Runner, repository *Repository) (*Manager, error) {
	manager := NewManager(inventory, runner)
	manager.repository = repository
	jobs, err := repository.LoadJobs()
	if err != nil {
		return nil, fmt.Errorf("load job history: %w", err)
	}
	for _, job := range jobs {
		if job.Status == "queued" || job.Status == "running" {
			now := time.Now().UTC()
			job.Status, job.Error, job.FinishedAt = "failed", "面板已重启，任务结果未确认，请检查应用状态后再操作。", &now
			job.ResultUnconfirmed = true
			for index := range job.Steps {
				step := &job.Steps[index]
				switch step.Status {
				case "running":
					step.Status, step.Error, step.FinishedAt = "failed", job.Error, &now
				case "pending":
					step.Status = "skipped"
				}
			}
			if err := repository.SaveJob(job); err != nil {
				return nil, fmt.Errorf("recover interrupted job: %w", err)
			}
		}
		manager.jobs[job.ID] = job
	}
	manager.pruneJobsLocked()
	return manager, nil
}
