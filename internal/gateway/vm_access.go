package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// vmAccess never goes into vm.json, a VM response, or the guest's cloud-init seed.
type vmAccess struct {
	subject string
	version int64
	hash    string
}

type accountCreator struct {
	manager *Manager
	access  vmAccess
}

func (c accountCreator) CreateWithProgress(ctx context.Context, owner, name, hash, image string,
	report func(CreateProgress),
) (VM, error) {
	return c.manager.createWithAccess(ctx, owner, name, hash, image, report, c.access)
}

const (
	rdpMemory     = 19 * 1024
	rdpIterations = 2
	rdpHashPrefix = "$argon2id$v=19$m=19456,t=2,p=1$"
)

func rdpPasswordHash(password string) (string, error) {
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt[:], rdpIterations, rdpMemory, 1, 32)
	defer clear(key)
	enc := base64.RawStdEncoding

	return rdpHashPrefix + enc.EncodeToString(salt[:]) + "$" + enc.EncodeToString(key), nil
}

// Accept only known cost settings. Never take memory or iteration counts from a database row.
func checkRDPPassword(hash, password string) bool {
	data, ok := strings.CutPrefix(hash, rdpHashPrefix)
	if !ok || len(data) != 22+1+43 {
		return false
	}
	a, b, ok := strings.Cut(data, "$")
	enc := base64.RawStdEncoding.Strict()
	salt, e1 := enc.DecodeString(a)
	want, e2 := enc.DecodeString(b)
	if !ok || e1 != nil || e2 != nil || len(salt) != 16 || len(want) != 32 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, rdpIterations, rdpMemory, 1, 32)
	defer clear(got)

	return subtle.ConstantTimeCompare(got, want) == 1
}

func (a *Accounts) current(ctx context.Context, sess browserSession) bool {
	var ok bool
	err := a.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id=? AND username=?
 AND version=? AND admin=? AND disabled=0 AND
 (SELECT count(*) FROM account_keys WHERE account_id=accounts.id) >= 1+admin)`,
		sess.subject, sess.owner, sess.version, sess.IsAdmin).Scan(&ok)

	return err == nil && ok
}

func (a *Accounts) checkVM(ctx context.Context, vm VM) error {
	var name string
	err := a.db.QueryRowContext(ctx, `SELECT username FROM vm_access v JOIN accounts a ON a.id=v.account_id
 WHERE v.vm_id=?`, vm.ID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: desktop %q lacks an account binding, use a fresh data directory", ErrInvalid, vm.ID)
	}
	if err != nil {
		return err
	}
	if name != vm.Owner {
		return ErrAuthentication
	}

	return nil
}

func (a *Accounts) bindVM(ctx context.Context, vm VM, access vmAccess) error {
	if access.hash == "" || access.subject == "" {
		return ErrAuthentication
	}
	res, err := a.db.ExecContext(ctx, `INSERT INTO vm_access(vm_id,account_id,password_hash)
 SELECT ?,id,? FROM accounts WHERE id=? AND username=? AND version=? AND disabled=0`,
		vm.ID, access.hash, access.subject, vm.Owner, access.version)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrAuthentication
	}

	return nil
}

func (a *Accounts) forgetVM(ctx context.Context, id string) error {
	_, err := a.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM vm_access WHERE vm_id=?", id)

	return err
}

func (a *Accounts) vmHash(ctx context.Context, sess browserSession, vm string) (string, error) {
	var h string
	err := a.db.QueryRowContext(ctx, `SELECT password_hash FROM vm_access WHERE vm_id=? AND account_id=?`,
		vm, sess.subject).Scan(&h)
	if err != nil || h == "" {
		return "", ErrAuthentication
	}

	return h, nil
}

func (a *Accounts) verifyRDP(ctx context.Context, sess browserSession, vm string, c rdpCredentials) error {
	if c.Username != sess.owner || !a.current(ctx, sess) {
		return ErrAuthentication
	}
	hash, err := a.vmHash(ctx, sess, vm)
	if err != nil || !checkRDPPassword(hash, c.Password) {
		return ErrAuthentication
	}
	// A reset or account change during the KDF must invalidate this attempt.
	fresh, err := a.vmHash(ctx, sess, vm)
	if err != nil || fresh != hash || !a.current(ctx, sess) {
		return ErrAuthentication
	}

	return nil
}

func (a *Accounts) resetRDP(ctx context.Context, sess browserSession, vm, hash string) error {
	return a.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE vm_access SET password_hash=? WHERE vm_id=? AND account_id=?
       AND EXISTS(SELECT 1 FROM accounts WHERE id=? AND disabled=0 AND version=?)`,
			hash, vm, sess.subject, sess.subject, sess.version)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrAuthentication
		}

		return accountEvent(ctx, tx, sess.subject, "reset-rdp", sess.subject)
	})
}
