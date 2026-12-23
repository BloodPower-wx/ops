package ops

func (r *Repository) loadTCPMonitors() ([]tcpMonitorConfig, error) {
	rows, err := r.db.Query(`SELECT id, name, address, interval_seconds, enabled FROM tcp_monitors`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var configs []tcpMonitorConfig
	for rows.Next() {
		var config tcpMonitorConfig
		if err := rows.Scan(&config.ID, &config.Name, &config.Address, &config.IntervalSeconds, &config.Enabled); err != nil {
			return nil, err
		}
		configs = append(configs, config)
	}
	return configs, rows.Err()
}

func (r *Repository) insertTCPMonitor(input TCPMonitorInput) (string, error) {
	var id string
	err := r.db.QueryRow(`INSERT INTO tcp_monitors (name, address, interval_seconds) VALUES (?, ?, ?) RETURNING id`,
		input.Name, input.Address, input.IntervalSeconds).Scan(&id)
	return id, err
}

func (r *Repository) updateTCPMonitor(id string, input TCPMonitorInput) error {
	_, err := r.db.Exec(`UPDATE tcp_monitors SET name = ?, address = ?, interval_seconds = ? WHERE id = ?`,
		input.Name, input.Address, input.IntervalSeconds, id)
	return err
}

func (r *Repository) setTCPMonitorEnabled(id string, enabled bool) error {
	_, err := r.db.Exec(`UPDATE tcp_monitors SET enabled = ? WHERE id = ?`, enabled, id)
	return err
}

func (r *Repository) deleteTCPMonitor(id string) error {
	_, err := r.db.Exec(`DELETE FROM tcp_monitors WHERE id = ?`, id)
	return err
}
