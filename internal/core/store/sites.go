package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

type AuthType string

const (
	AuthPassword AuthType = "password"
	AuthKey      AuthType = "key"
	AuthAgent    AuthType = "agent"
)

type Site struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	GroupName              string   `json:"groupName"`
	Host                   string   `json:"host"`
	Port                   int      `json:"port"`
	Username               string   `json:"username"`
	AuthType               AuthType `json:"authType"`
	KeyPath                string   `json:"keyPath"`
	DefaultRemoteDir       string   `json:"defaultRemoteDir"` // Empty uses the SFTP server's initial directory.
	AllowS2SEphemeralKey   bool     `json:"allowS2SEphemeralKey"`
	S2SPasswordInitiatorID string   `json:"s2sPasswordInitiatorId"` // Empty disables reuse of this site's password.
	ConservativeMove       bool     `json:"conservativeMove"`
	SftpCopyFullHash       bool     `json:"sftpCopyFullHash"`
	CreatedAt              int64    `json:"createdAt"`
	UpdatedAt              int64    `json:"updatedAt"`
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (d *DB) ListSites() ([]Site, error) {
	rows, err := d.sql.Query(`
		SELECT id, name, group_name, host, port, username, auth_type, key_path,
		       default_remote_dir, allow_s2s_ephemeral_key, conservative_move,
		       sftp_copy_full_hash, s2s_password_initiator_id, created_at, updated_at
		FROM sites
		ORDER BY group_name ASC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sites := make([]Site, 0)
	for rows.Next() {
		var s Site
		var authType string
		var allowS2S, consMove, copyFull int
		if err := rows.Scan(
			&s.ID, &s.Name, &s.GroupName, &s.Host, &s.Port, &s.Username,
			&authType, &s.KeyPath, &s.DefaultRemoteDir,
			&allowS2S, &consMove, &copyFull, &s.S2SPasswordInitiatorID, &s.CreatedAt, &s.UpdatedAt,
		); err != nil {
			return nil, err
		}
		s.AuthType = AuthType(authType)
		s.AllowS2SEphemeralKey = allowS2S != 0
		s.ConservativeMove = consMove != 0
		s.SftpCopyFullHash = copyFull != 0
		sites = append(sites, s)
	}
	return sites, rows.Err()
}

func (d *DB) GetSite(id string) (Site, error) {
	var s Site
	var authType string
	var allowS2S, consMove, copyFull int
	err := d.sql.QueryRow(`
		SELECT id, name, group_name, host, port, username, auth_type, key_path,
		       default_remote_dir, allow_s2s_ephemeral_key, conservative_move,
		       sftp_copy_full_hash, s2s_password_initiator_id, created_at, updated_at
		FROM sites WHERE id = ?`, id).Scan(
		&s.ID, &s.Name, &s.GroupName, &s.Host, &s.Port, &s.Username,
		&authType, &s.KeyPath, &s.DefaultRemoteDir,
		&allowS2S, &consMove, &copyFull, &s.S2SPasswordInitiatorID, &s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		return Site{}, err
	}
	s.AuthType = AuthType(authType)
	s.AllowS2SEphemeralKey = allowS2S != 0
	s.ConservativeMove = consMove != 0
	s.SftpCopyFullHash = copyFull != 0
	return s, nil
}

func (d *DB) UpsertSite(s Site) (Site, error) {
	now := time.Now().Unix()
	s.Host = strings.TrimSpace(s.Host)
	s.Username = strings.TrimSpace(s.Username)
	// The host is used in known_hosts entries and as the SSH dial target.
	if s.Host == "" || strings.ContainsAny(s.Host, " \t\r\n\x00/@,") {
		return Site{}, fmt.Errorf("invalid site host %q", s.Host)
	}
	// SSH takes the username separately, and some gateways use user@cluster logins.
	if s.Username == "" || strings.ContainsAny(s.Username, " \t\r\n\x00,") {
		return Site{}, fmt.Errorf("invalid site username %q", s.Username)
	}
	if s.Port == 0 {
		s.Port = 22
	}
	if s.Port < 0 || s.Port > 65535 {
		return Site{}, fmt.Errorf("invalid site port %d", s.Port)
	}
	if s.AuthType == "" {
		s.AuthType = AuthPassword
	}
	if s.AuthType != AuthPassword {
		s.S2SPasswordInitiatorID = ""
	}
	newSite := s.ID == ""
	if newSite {
		s.ID = uuid.NewString()
		s.CreatedAt = now
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return Site{}, err
	}
	defer tx.Rollback()
	if !newSite {
		var existing Site
		err := tx.QueryRow(`SELECT host, port, username, auth_type, created_at FROM sites WHERE id = ?`, s.ID).
			Scan(&existing.Host, &existing.Port, &existing.Username, &existing.AuthType, &existing.CreatedAt)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if s.CreatedAt == 0 {
				s.CreatedAt = now
			}
		case err != nil:
			return Site{}, err
		default:
			if s.CreatedAt == 0 {
				s.CreatedAt = existing.CreatedAt
			}
			if s.Host != existing.Host || s.Port != existing.Port || s.Username != existing.Username {
				// A profile ID can be reused for a different SSH identity. Require
				// fresh consent in both roles when the identity changes.
				s.S2SPasswordInitiatorID = ""
				if _, err := tx.Exec(`UPDATE sites SET s2s_password_initiator_id = '' WHERE s2s_password_initiator_id = ?`, s.ID); err != nil {
					return Site{}, err
				}
			}
			if s.AuthType != existing.AuthType {
				s.S2SPasswordInitiatorID = ""
			}
		}
	}
	if s.S2SPasswordInitiatorID != "" {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sites WHERE id = ? AND id != ?)`,
			s.S2SPasswordInitiatorID, s.ID).Scan(&exists); err != nil {
			return Site{}, err
		}
		if !exists {
			return Site{}, errors.New("select another saved site to initiate password direct transfer")
		}
	}
	s.UpdatedAt = now

	_, err = tx.Exec(`
		INSERT INTO sites (
			id, name, group_name, host, port, username, auth_type, key_path,
			default_remote_dir, allow_s2s_ephemeral_key, conservative_move,
			sftp_copy_full_hash, s2s_password_initiator_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			group_name = excluded.group_name,
			host = excluded.host,
			port = excluded.port,
			username = excluded.username,
			auth_type = excluded.auth_type,
			key_path = excluded.key_path,
			default_remote_dir = excluded.default_remote_dir,
			allow_s2s_ephemeral_key = excluded.allow_s2s_ephemeral_key,
			conservative_move = excluded.conservative_move,
			sftp_copy_full_hash = excluded.sftp_copy_full_hash,
			s2s_password_initiator_id = excluded.s2s_password_initiator_id,
			updated_at = excluded.updated_at`,
		s.ID, s.Name, s.GroupName, s.Host, s.Port, s.Username, string(s.AuthType),
		s.KeyPath, s.DefaultRemoteDir, boolToInt(s.AllowS2SEphemeralKey),
		boolToInt(s.ConservativeMove), boolToInt(s.SftpCopyFullHash), s.S2SPasswordInitiatorID,
		s.CreatedAt, s.UpdatedAt,
	)
	if err != nil {
		return Site{}, err
	}
	if err := tx.Commit(); err != nil {
		return Site{}, err
	}
	return s, nil
}

func (d *DB) DeleteSite(id string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE sites SET s2s_password_initiator_id = '' WHERE s2s_password_initiator_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sites WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}
