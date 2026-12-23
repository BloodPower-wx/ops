package ops

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const uploadJar = "upload-jar"

type JarChange struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Backup bool   `json:"backup"`
}

// LockJarPublication excludes lifecycle operations for every registered app
// with a directory that contains the upload target.
func (m *Manager) LockJarPublication(ctx context.Context, service Service, path string) ([]Service, func(), error) {
	scopes, err := m.lockJarScopes(ctx, service, path)
	if err != nil {
		return nil, nil, err
	}
	return scopes.apps, scopes.close, nil
}

// WithJarUpload reserves the service during the upload. The callback records
// the candidate before publishing it and reports whether the rename committed.
func (m *Manager) WithJarUpload(id string, upload func(Service, func(JarChange) error) (bool, error)) (Job, error) {
	service, release, err := m.reserveService(id)
	if err != nil {
		return Job{}, err
	}
	defer release()
	var job Job
	committed, uploadErr := upload(service, func(change JarChange) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		now := time.Now().UTC()
		var err error
		job, err = m.createJobLocked(Job{
			Action: uploadJar, TargetName: service.Name, Status: "running", StartedAt: &now,
			Steps: []Step{{ServiceID: id, Action: uploadJar, Status: "running", StartedAt: &now, Jar: &change}},
		})
		return err
	})
	if job.ID == "" {
		return Job{}, uploadErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	step := &job.Steps[0]
	finished := time.Now().UTC()
	job.FinishedAt, step.FinishedAt = &finished, &finished
	if committed {
		job.Status, step.Status = "succeeded", "succeeded"
		step.Output = fmt.Sprintf("已上传 %s，%d 字节，SHA-256 %s", step.Jar.Path, step.Jar.Size, step.Jar.SHA256)
		if step.Jar.Backup {
			step.Output += "；已保存上一版备份"
		}
		if uploadErr != nil {
			job.Warning = uploadErr.Error()
		}
	} else {
		if uploadErr == nil {
			uploadErr = errors.New("JAR 未发布")
		}
		job.Status, step.Status = "failed", "failed"
		step.Error = uploadErr.Error()
	}
	if err := m.storeJobLocked(job); err != nil && committed {
		job = m.jobs[job.ID]
		job.Warning = errors.Join(uploadErr, errors.New(job.Error)).Error()
		m.jobs[job.ID] = job
	}
	recorded := cloneJob(m.jobs[job.ID])
	m.pruneJobsLocked()
	if committed {
		uploadErr = nil
	}
	return recorded, uploadErr
}
