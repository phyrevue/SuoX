package store

import (
	"database/sql"
	"encoding/json"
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
	ID                      string   `json:"id"`
	Name                    string   `json:"name"`
	GroupName               string   `json:"groupName"`
	Host                    string   `json:"host"`
	Port                    int      `json:"port"`
	Username                string   `json:"username"`
	AuthType                AuthType `json:"authType"`
	KeyPath                 string   `json:"keyPath"`
	DefaultRemoteDir        string   `json:"defaultRemoteDir"` // Empty uses the SFTP server's initial directory.
	AllowS2SEphemeralKey    bool     `json:"allowS2SEphemeralKey"`
	S2SPasswordInitiatorID  string   `json:"s2sPasswordInitiatorId"` // Legacy single-value API field.
	S2SPasswordInitiatorIDs []string `json:"s2sPasswordInitiatorIds,omitempty"`
	ConservativeMove        bool     `json:"conservativeMove"`
	SftpCopyFullHash        bool     `json:"sftpCopyFullHash"`
	AgentOptIn              bool     `json:"agentOptIn"`
	CreatedAt               int64    `json:"createdAt"`
	UpdatedAt               int64    `json:"updatedAt"`
}

// PasswordS2SInitiators returns the unique authorized initiator IDs while
// accepting the legacy single-value field used by older clients.
func (s Site) PasswordS2SInitiators() []string {
	ids := make([]string, 0, len(s.S2SPasswordInitiatorIDs)+1)
	seen := make(map[string]struct{}, cap(ids))
	appendID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, id := range s.S2SPasswordInitiatorIDs {
		appendID(id)
	}
	appendID(s.S2SPasswordInitiatorID)
	return ids
}

func normalizePasswordS2SInitiators(s *Site) {
	s.S2SPasswordInitiatorIDs = s.PasswordS2SInitiators()
	if len(s.S2SPasswordInitiatorIDs) > 0 {
		s.S2SPasswordInitiatorID = s.S2SPasswordInitiatorIDs[0]
	} else {
		s.S2SPasswordInitiatorID = ""
	}
}

func encodePasswordS2SInitiators(ids []string) (string, error) {
	if len(ids) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return "", fmt.Errorf("encode password S2S initiators: %w", err)
	}
	return string(b), nil
}

func decodePasswordS2SInitiators(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil
	}
	return ids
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
		       sftp_copy_full_hash, s2s_password_initiator_id, s2s_password_initiator_ids,
		       agent_opt_in, created_at, updated_at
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
		var allowS2S, consMove, copyFull, agentOptIn int
		var initiatorIDsJSON string
		if err := rows.Scan(
			&s.ID, &s.Name, &s.GroupName, &s.Host, &s.Port, &s.Username,
			&authType, &s.KeyPath, &s.DefaultRemoteDir,
			&allowS2S, &consMove, &copyFull, &s.S2SPasswordInitiatorID, &initiatorIDsJSON,
			&agentOptIn, &s.CreatedAt, &s.UpdatedAt,
		); err != nil {
			return nil, err
		}
		s.AuthType = AuthType(authType)
		s.AllowS2SEphemeralKey = allowS2S != 0
		s.ConservativeMove = consMove != 0
		s.SftpCopyFullHash = copyFull != 0
		s.AgentOptIn = agentOptIn != 0
		s.S2SPasswordInitiatorIDs = decodePasswordS2SInitiators(initiatorIDsJSON)
		normalizePasswordS2SInitiators(&s)
		sites = append(sites, s)
	}
	return sites, rows.Err()
}

func (d *DB) GetSite(id string) (Site, error) {
	var s Site
	var authType string
	var allowS2S, consMove, copyFull, agentOptIn int
	var initiatorIDsJSON string
	err := d.sql.QueryRow(`
		SELECT id, name, group_name, host, port, username, auth_type, key_path,
		       default_remote_dir, allow_s2s_ephemeral_key, conservative_move,
		       sftp_copy_full_hash, s2s_password_initiator_id, s2s_password_initiator_ids,
		       agent_opt_in, created_at, updated_at
		FROM sites WHERE id = ?`, id).Scan(
		&s.ID, &s.Name, &s.GroupName, &s.Host, &s.Port, &s.Username,
		&authType, &s.KeyPath, &s.DefaultRemoteDir,
		&allowS2S, &consMove, &copyFull, &s.S2SPasswordInitiatorID, &initiatorIDsJSON,
		&agentOptIn, &s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		return Site{}, err
	}
	s.AuthType = AuthType(authType)
	s.AllowS2SEphemeralKey = allowS2S != 0
	s.ConservativeMove = consMove != 0
	s.SftpCopyFullHash = copyFull != 0
	s.AgentOptIn = agentOptIn != 0
	s.S2SPasswordInitiatorIDs = decodePasswordS2SInitiators(initiatorIDsJSON)
	normalizePasswordS2SInitiators(&s)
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
	normalizePasswordS2SInitiators(&s)
	if s.AuthType != AuthPassword {
		s.S2SPasswordInitiatorIDs = nil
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
				s.S2SPasswordInitiatorIDs = nil
				if err := removePasswordS2SInitiator(tx, s.ID); err != nil {
					return Site{}, err
				}
			}
			if s.AuthType != existing.AuthType {
				s.S2SPasswordInitiatorID = ""
				s.S2SPasswordInitiatorIDs = nil
			}
		}
	}
	normalizePasswordS2SInitiators(&s)
	for _, initiatorID := range s.S2SPasswordInitiatorIDs {
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sites WHERE id = ? AND id != ?)`,
			initiatorID, s.ID).Scan(&exists); err != nil {
			return Site{}, err
		}
		if !exists {
			return Site{}, errors.New("select another saved site to initiate password direct transfer")
		}
	}
	initiatorIDsJSON, err := encodePasswordS2SInitiators(s.S2SPasswordInitiatorIDs)
	if err != nil {
		return Site{}, err
	}
	s.UpdatedAt = now

	_, err = tx.Exec(`
		INSERT INTO sites (
			id, name, group_name, host, port, username, auth_type, key_path,
			default_remote_dir, allow_s2s_ephemeral_key, conservative_move,
			sftp_copy_full_hash, s2s_password_initiator_id, s2s_password_initiator_ids,
			agent_opt_in, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
			s2s_password_initiator_ids = excluded.s2s_password_initiator_ids,
			agent_opt_in = excluded.agent_opt_in,
			updated_at = excluded.updated_at`,
		s.ID, s.Name, s.GroupName, s.Host, s.Port, s.Username, string(s.AuthType),
		s.KeyPath, s.DefaultRemoteDir, boolToInt(s.AllowS2SEphemeralKey),
		boolToInt(s.ConservativeMove), boolToInt(s.SftpCopyFullHash), s.S2SPasswordInitiatorID,
		initiatorIDsJSON, boolToInt(s.AgentOptIn),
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
	if err := removePasswordS2SInitiator(tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sites WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func removePasswordS2SInitiator(tx *sql.Tx, removedID string) error {
	rows, err := tx.Query(`SELECT id, s2s_password_initiator_id, s2s_password_initiator_ids FROM sites WHERE id != ?`, removedID)
	if err != nil {
		return err
	}
	defer rows.Close()
	type update struct {
		id  string
		ids []string
	}
	var updates []update
	for rows.Next() {
		var siteID, legacy, raw string
		if err := rows.Scan(&siteID, &legacy, &raw); err != nil {
			return err
		}
		s := Site{S2SPasswordInitiatorID: legacy, S2SPasswordInitiatorIDs: decodePasswordS2SInitiators(raw)}
		ids := s.PasswordS2SInitiators()
		filtered := ids[:0]
		for _, id := range ids {
			if id != removedID {
				filtered = append(filtered, id)
			}
		}
		if len(filtered) == len(ids) {
			continue
		}
		updates = append(updates, update{id: siteID, ids: filtered})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range updates {
		encoded, err := encodePasswordS2SInitiators(item.ids)
		if err != nil {
			return err
		}
		legacy := ""
		if len(item.ids) > 0 {
			legacy = item.ids[0]
		}
		if _, err := tx.Exec(`UPDATE sites SET s2s_password_initiator_id = ?, s2s_password_initiator_ids = ? WHERE id = ?`, legacy, encoded, item.id); err != nil {
			return err
		}
	}
	return nil
}
