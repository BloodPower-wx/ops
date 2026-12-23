package ops

import (
	"database/sql"
	"errors"
	"time"
)

func (r *Repository) saveJarLaunch(serviceID string, launch trackedJarLaunch) error {
	_, err := r.db.Exec(`INSERT INTO jar_launches(service_id, app_dir, path, sha256, confirmed_at, pid, process_identity)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(service_id) DO UPDATE SET app_dir=excluded.app_dir, path=excluded.path,
			sha256=excluded.sha256, confirmed_at=excluded.confirmed_at, pid=excluded.pid,
			process_identity=excluded.process_identity`,
		serviceID, launch.appDir, launch.Path, launch.SHA256, launch.ConfirmedAt.UnixNano(), launch.PID, launch.identity)
	return err
}

func (r *Repository) loadJarLaunch(serviceID string) (trackedJarLaunch, error) {
	var launch trackedJarLaunch
	var confirmed int64
	err := r.db.QueryRow(`SELECT app_dir, path, sha256, confirmed_at, pid, process_identity
		FROM jar_launches WHERE service_id=?`, serviceID).
		Scan(&launch.appDir, &launch.Path, &launch.SHA256, &confirmed, &launch.PID, &launch.identity)
	if errors.Is(err, sql.ErrNoRows) {
		return trackedJarLaunch{}, nil
	}
	launch.ConfirmedAt = time.Unix(0, confirmed).UTC()
	return launch, err
}
