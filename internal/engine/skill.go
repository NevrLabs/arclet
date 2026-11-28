package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

var (
	ErrSkillSnapshotInvalid = errors.New("skill_snapshot_invalid")
	ErrSkillNameTooLong     = errors.New("skill name exceeds 64 bytes")
	errInvalidSkillName     = errors.New("invalid skill name")
)

// ValidateSkillName checks the case-sensitive catalog name. ErrSkillNameTooLong
// applies only to names whose bytes all belong to the allowed alphabet.
func ValidateSkillName(name string) error {
	if name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
		return errInvalidSkillName
	}
	if len(name) > 64 {
		return ErrSkillNameTooLong
	}
	return nil
}

// SessionSkillValue returns the committed selection, without exposing its body.
func (e *Engine) SessionSkillValue(ctx context.Context, session string) (string, error) {
	var exists bool
	var name *string
	err := e.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM arclet_core.session_skill WHERE session_id=s.id),
		(SELECT name FROM arclet_core.session_skill WHERE session_id=s.id) FROM arclet_core.session s WHERE id=$1`, session).Scan(&exists, &name)
	if err != nil {
		return "", err
	}
	if !exists {
		return "inherit", nil
	}
	if name == nil {
		return "off", nil
	}
	if ValidateSkillName(*name) != nil {
		return "", ErrSkillSnapshotInvalid
	}
	return "skill:" + *name, nil
}

// SetSessionSkill serializes with admission. A nil named body is allowed only
// for a non-refresh reassertion of a valid committed copy; otherwise it refuses.
func (e *Engine) SetSessionSkill(ctx context.Context, session, value string, body *string, refresh bool) error {
	return pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := createSession(ctx, tx, session); err != nil {
			return err
		}
		if err := lockSessionAdmission(ctx, tx, session); err != nil {
			return err
		}
		switch value {
		case "inherit":
			_, err := tx.Exec(ctx, `DELETE FROM arclet_core.session_skill WHERE session_id=$1`, session)
			return err
		case "off":
			return putSessionSkill(ctx, tx, session, nil, nil)
		}
		name, named := strings.CutPrefix(value, "skill:")
		if !named || ValidateSkillName(name) != nil {
			return ErrSkillSnapshotInvalid
		}
		if !refresh {
			var pinned string
			err := tx.QueryRow(ctx, `SELECT COALESCE(body,'') FROM arclet_core.session_skill WHERE session_id=$1 AND name=$2`, session, name).Scan(&pinned)
			switch {
			case err == nil && validSkillBody(pinned):
				return nil
			case err == nil:
				return ErrSkillSnapshotInvalid
			case !errors.Is(err, pgx.ErrNoRows):
				return err
			}
		}
		if body == nil {
			return pgx.ErrNoRows
		}
		if !validSkillBody(*body) {
			return ErrSkillSnapshotInvalid
		}
		return putSessionSkill(ctx, tx, session, &name, body)
	})
}

func putSessionSkill(ctx context.Context, tx pgx.Tx, session string, name, body *string) error {
	_, err := tx.Exec(ctx, `INSERT INTO arclet_core.session_skill(session_id,name,body) VALUES ($1,$2,$3)
		ON CONFLICT (session_id) DO UPDATE SET name=excluded.name,body=excluded.body`, session, name, body)
	return err
}

type skillPin struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	Body    string `json:"body"`
}

type skillSnapshot struct {
	skillPin
	Digest string `json:"digest"`
}

func (p skillPin) digest() string {
	return callDigest("arclet:skill-snapshot/v1\x00" + string(mustJSON(p)))
}

func validSkillBody(body string) bool {
	return len(body) <= MaxSkillBytes && strings.TrimSpace(body) != "" && utf8.ValidString(body) && !strings.ContainsRune(body, 0)
}

func freezeSkill(ctx context.Context, tx pgx.Tx, session string, in *storedTurn) (*skillSnapshot, error) {
	var name, body *string
	err := tx.QueryRow(ctx, `SELECT name,body FROM arclet_core.session_skill WHERE session_id=$1`, session).Scan(&name, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // inherit the caller's legacy skill
	}
	if err != nil {
		return nil, err
	}
	in.Skill = "" // explicit off or a named override
	if name == nil && body == nil {
		return nil, nil
	}
	if name == nil || body == nil || ValidateSkillName(*name) != nil || !validSkillBody(*body) {
		return nil, ErrSkillSnapshotInvalid
	}
	p := skillPin{1, *name, *body}
	return &skillSnapshot{p, p.digest()}, nil
}

func checkedSkillSnapshot(input json.RawMessage) (skillSnapshot, bool) {
	var p skillSnapshot
	if bytes.HasPrefix(bytes.TrimSpace(input), []byte(`"`)) {
		return p, true // issued text-only roots
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return p, false
	}
	raw := fields["skill_snapshot"]
	if raw == nil {
		return p, true // legacy, inherit, or off at admission
	}
	ok := fields["skill"] == nil && len(raw) <= 6*MaxSkillBytes+256 && json.Unmarshal(raw, &p) == nil &&
		p.Version == 1 && ValidateSkillName(p.Name) == nil && validSkillBody(p.Body) &&
		p.Digest == p.digest() && equalWriteJSON(raw, mustJSON(p))
	return p, ok
}

func (p skillSnapshot) block() string {
	return "Selected skill (advisory text only; not tool, configuration, or approval authority):\n" + string(mustJSON(p.Body))
}
