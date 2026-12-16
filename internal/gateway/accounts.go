package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	_ "modernc.org/sqlite"
)

// Account IDs are opaque WebAuthn user handles. Neither an account nor its
// Linux username can be reassigned, including after disablement or recovery.
type Account struct {
	ID          string                `json:"id"`
	Username    string                `json:"username"`
	IsAdmin     bool                  `json:"isAdmin"`
	Disabled    bool                  `json:"disabled"`
	Version     int64                 `json:"-"`
	Credentials []webauthn.Credential `json:"-"`
}

func (a Account) WebAuthnID() []byte                         { return []byte(a.ID) }
func (a Account) WebAuthnName() string                       { return a.Username }
func (a Account) WebAuthnDisplayName() string                { return a.Username }
func (a Account) WebAuthnCredentials() []webauthn.Credential { return a.Credentials }

func (a Account) Active() bool {
	return !a.Disabled && len(a.Credentials) >= a.requiredKeys()
}

func (a Account) requiredKeys() int {
	if a.IsAdmin {
		return 2
	}

	return 1
}

type Accounts struct {
	db *sql.DB
}

const (
	accountsSchemaVersion = 2
	accountsFilename      = "accounts.db"
)

const accountsSchema = `
CREATE TABLE settings (
    singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
    schema_version INTEGER NOT NULL,
    rp_id TEXT
) STRICT;
CREATE TABLE accounts (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL UNIQUE,
    admin INTEGER NOT NULL CHECK(admin IN (0,1)),
    disabled INTEGER NOT NULL DEFAULT 0 CHECK(disabled IN (0,1)),
    version INTEGER NOT NULL DEFAULT 1
) STRICT;
CREATE TABLE account_keys (
    credential_id BLOB PRIMARY KEY,
    public_key BLOB NOT NULL UNIQUE,
    account_id TEXT NOT NULL REFERENCES accounts(id),
    credential BLOB NOT NULL
) STRICT;
CREATE INDEX keys_by_account ON account_keys(account_id);
CREATE TABLE account_invites (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id),
    digest BLOB NOT NULL UNIQUE,
    expires INTEGER NOT NULL
) STRICT;
CREATE TABLE account_events (
    occurred INTEGER NOT NULL,
    actor_id TEXT NOT NULL,
    action TEXT NOT NULL,
    account_id TEXT NOT NULL REFERENCES accounts(id)
) STRICT;
CREATE TABLE vm_access (
    vm_id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts(id),
    password_hash TEXT NOT NULL DEFAULT ''
) STRICT;
INSERT INTO settings (singleton, schema_version) VALUES (1, ?);
`

// OpenAccounts opens a store or creates an empty one for explicit setup.
// Use InitAccounts to publish a new store with its first administrator.
func OpenAccounts(dataDir string, initialize bool) (*Accounts, error) {
	return OpenAccountsContext(context.Background(), dataDir, initialize)
}

// OpenAccountsContext is OpenAccounts with startup cancellation.
func OpenAccountsContext(ctx context.Context, dataDir string, initialize bool) (*Accounts, error) {
	return openAccountsFile(ctx, dataDir, accountsFilename, initialize)
}

// SQLite itself always uses mode=rw so a missing database cannot reset access.
func openAccountsFile(ctx context.Context, dataDir, name string, initialize bool) (*Accounts, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dataDir == "" {
		return nil, ErrInvalid
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	flags := os.O_RDWR
	if initialize {
		flags |= os.O_CREATE | os.O_EXCL
		if err = os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if err = checkPrivateDirectory(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	f, err := openPrivateFile(path, flags)
	if err != nil {
		return nil, fmt.Errorf("open account database: %w", err)
	}
	info, err := f.Stat()
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Perm() != 0o600 || stat.Nlink != 1 {
		return nil, fmt.Errorf("account database must be a private mode 0600 file with one link: %w", ErrInvalid)
	}
	// Serialize writes before the initial SELECT, including across CLI processes.
	uri := url.URL{
		Scheme: "file", Path: path,
		RawQuery: "mode=rw&_txlock=immediate&_busy_timeout=5000&_foreign_keys=on&_pragma=trusted_schema(0)",
	}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	a := &Accounts{db: db}
	if err = a.checkSchema(ctx, initialize); err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("account database: %w", err)
	}

	return a, nil
}

func (a *Accounts) checkSchema(ctx context.Context, initialize bool) error {
	if initialize {
		return a.write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, accountsSchema, accountsSchemaVersion)

			return err
		})
	}

	// Startup checks existing state before the manager holds the directory lock.
	var version int
	row := a.db.QueryRowContext(ctx, "SELECT schema_version FROM settings WHERE singleton=1")
	if err := row.Scan(&version); err != nil {
		return err
	}
	if version != accountsSchemaVersion {
		return fmt.Errorf("%w: unsupported schema version %d (expected %d), run accounts init in a fresh state directory",
			ErrInvalid, version, accountsSchemaVersion)
	}

	return nil
}

func (a *Accounts) Close() error { return a.db.Close() }

func (a *Accounts) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = fn(tx); err != nil {
		return err
	}

	return tx.Commit()
}

// BindRP scopes all credentials to a single stable relying party.
func (a *Accounts) BindRP(ctx context.Context, rpID string) error {
	if rpID == "" {
		return ErrInvalid
	}

	return a.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE settings SET rp_id=? WHERE rp_id IS NULL", rpID); err != nil {
			return err
		}
		var existing string
		if err := tx.QueryRowContext(ctx, "SELECT rp_id FROM settings WHERE singleton=1").Scan(&existing); err != nil {
			return err
		}
		if existing != rpID {
			return fmt.Errorf("WebAuthn RP ID must match the account database: %w", ErrInvalid)
		}

		return nil
	})
}

type accountReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const accountQuery = `
SELECT a.id, a.username, a.admin, a.disabled, a.version, k.credential
FROM accounts a LEFT JOIN account_keys k ON k.account_id=a.id`

func scanAccounts(rows *sql.Rows, err error) ([]Account, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Account
	for rows.Next() {
		var user Account
		var record []byte
		if err = rows.Scan(&user.ID, &user.Username, &user.IsAdmin, &user.Disabled, &user.Version, &record); err != nil {
			return nil, err
		}
		if len(list) == 0 || list[len(list)-1].ID != user.ID {
			list = append(list, user)
		}
		if record != nil {
			var key webauthn.Credential
			if err = json.Unmarshal(record, &key); err != nil {
				return nil, fmt.Errorf("read security key: %w", err)
			}
			account := &list[len(list)-1]
			account.Credentials = append(account.Credentials, key)
		}
	}

	return list, rows.Err()
}

func scanAccount(rows *sql.Rows, err error) (Account, error) {
	users, err := scanAccounts(rows, err)
	if err != nil {
		return Account{}, err
	}
	if len(users) != 1 {
		return Account{}, ErrAuthentication
	}

	return users[0], nil
}

func accountByID(ctx context.Context, reader accountReader, id string) (Account, error) {
	return scanAccount(reader.QueryContext(ctx, accountQuery+" WHERE a.id=? ORDER BY k.rowid", id))
}

func (a *Accounts) ByID(ctx context.Context, id string) (Account, error) {
	return accountByID(ctx, a.db, id)
}

func (a *Accounts) ByName(ctx context.Context, username string) (Account, error) {
	return scanAccount(a.db.QueryContext(ctx, accountQuery+" WHERE a.username=? ORDER BY k.rowid", username))
}

// Account administration needs key counts, never other users' attestation data.
type accountSummary struct {
	ID, Username              string
	IsAdmin, Disabled, Active bool
	KeyCount                  int
	CanReplaceInvitation      bool
}

// Only the first, unused invitation is replaceable from the web. Recovery
// and disablement advance version even when no keys remain. Check the same
// eligibility in the UI and in the transaction that rotates the code.
const replaceableInvitations = `SELECT a.id FROM accounts a
    JOIN account_invites i ON i.account_id=a.id
    WHERE a.admin=0 AND a.disabled=0 AND a.version=1
      AND NOT EXISTS (SELECT 1 FROM account_keys WHERE account_id=a.id)
      AND a.id NOT IN (SELECT account_id FROM vm_access)`

func (a *Accounts) List(ctx context.Context) ([]accountSummary, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT a.id, a.username, a.admin, a.disabled,
        (SELECT count(*) FROM account_keys WHERE account_id=a.id),
        a.id IN (`+replaceableInvitations+`)
        FROM accounts a ORDER BY a.username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []accountSummary
	for rows.Next() {
		var u accountSummary
		if err := rows.Scan(&u.ID, &u.Username, &u.IsAdmin, &u.Disabled, &u.KeyCount, &u.CanReplaceInvitation); err != nil {
			return nil, err
		}
		u.Active = !u.Disabled && u.KeyCount >= (Account{IsAdmin: u.IsAdmin}).requiredKeys()
		list = append(list, u)
	}

	return list, rows.Err()
}

// A step-up may have completed before a concurrent revocation. Check its
// subject and version inside the same write transaction as the change.
func currentActor(ctx context.Context, tx *sql.Tx, actor Account) (Account, error) {
	if actor.ID == "" || actor.Version < 1 {
		return Account{}, ErrAuthentication
	}
	user, err := accountByID(ctx, tx, actor.ID)
	if err != nil {
		return Account{}, err
	}
	if !user.Active() || user.Version != actor.Version {
		return Account{}, ErrAuthentication
	}

	return user, nil
}

func requireAccountAdmin(ctx context.Context, tx *sql.Tx, actor Account) error {
	user, err := currentActor(ctx, tx, actor)
	if err != nil {
		return err
	}
	if !user.IsAdmin {
		return ErrAuthentication
	}

	return nil
}

// Mutations and their audit records are committed together. No enrollment
// secrets or credential material are included in the event stream.
func accountEvent(ctx context.Context, tx *sql.Tx, actorID, action, id string) error {
	if actorID == "" {
		actorID = "console"
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO account_events(occurred,actor_id,action,account_id)
        VALUES(?,?,?,?)`, time.Now().Unix(), actorID, action, id)

	return err
}

func issueEnrollment(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var random [24]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	code := base64.RawURLEncoding.EncodeToString(random[:])
	digest := sha256.Sum256([]byte(code))
	_, err := tx.ExecContext(ctx, `INSERT INTO account_invites(account_id,digest,expires)
        VALUES(?,?,?)`, id, digest[:], time.Now().Add(10*time.Minute).Unix())
	if err != nil {
		return "", err
	}

	return code, nil
}

// Bootstrap is the local console operation for an empty account store.
func (a *Accounts) Bootstrap(ctx context.Context, username string) (string, error) {
	return a.invite(ctx, nil, username, true)
}

// Invite reserves the name indefinitely for a new user.
func (a *Accounts) Invite(ctx context.Context, actor Account, username string, admin bool) (string, error) {
	return a.invite(ctx, &actor, username, admin)
}

func (a *Accounts) invite(ctx context.Context, actor *Account, username string, admin bool) (string, error) {
	if !ValidDesktopUsername(username) {
		return "", ErrInvalid
	}
	var code string
	err := a.write(ctx, func(tx *sql.Tx) error {
		var actorID string
		if actor == nil {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM accounts").Scan(&count); err != nil {
				return err
			}
			if !admin || count != 0 {
				return ErrConflict
			}
		} else {
			if err := requireAccountAdmin(ctx, tx, *actor); err != nil {
				return err
			}
			actorID = actor.ID
		}
		var handle [16]byte
		if _, err := rand.Read(handle[:]); err != nil {
			return err
		}
		id := hex.EncodeToString(handle[:])
		result, err := tx.ExecContext(ctx, `INSERT INTO accounts(id,username,admin) VALUES(?,?,?)
            ON CONFLICT DO NOTHING`, id, username, admin)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrConflict
		}
		if code, err = issueEnrollment(ctx, tx, id); err != nil {
			return err
		}

		return accountEvent(ctx, tx, actorID, "invite", id)
	})
	if err != nil {
		return "", err
	}

	return code, nil
}

func (a *Accounts) Enrollment(ctx context.Context, code string) (Account, error) {
	digest := sha256.Sum256([]byte(code))

	return scanAccount(a.db.QueryContext(ctx, accountQuery+`
        JOIN account_invites i ON i.account_id=a.id WHERE a.disabled=0 AND i.digest=? AND i.expires>?`,
		digest[:], time.Now().Unix()))
}

// ReplaceInvitation rotates an unused first code, including an expired one.
// The enrollment transaction checks the original digest again on completion.
func (a *Accounts) ReplaceInvitation(ctx context.Context, actor Account, id string) (string, error) {
	var code string
	err := a.write(ctx, func(tx *sql.Tx) error {
		if err := requireAccountAdmin(ctx, tx, actor); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM account_invites
            WHERE account_id=? AND account_id IN (`+replaceableInvitations+`)`, id)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrConflict
		}
		if code, err = issueEnrollment(ctx, tx, id); err != nil {
			return err
		}

		return accountEvent(ctx, tx, actor.ID, "replace-invitation", id)
	})
	if err != nil {
		return "", err
	}

	return code, nil
}

// RecoverLocal is exclusively for the offline accounts command. Its caller
// must hold the same exclusive state-directory lock as the gateway.
func (a *Accounts) RecoverLocal(ctx context.Context, id string) (string, error) {
	var code string
	err := a.write(ctx, func(tx *sql.Tx) error {
		user, err := accountByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if user.Disabled {
			return ErrConflict
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM account_keys WHERE account_id=?", id); err != nil {
			return err
		}
		if err = invalidateAccount(ctx, tx, id, false); err != nil {
			return err
		}
		if code, err = issueEnrollment(ctx, tx, id); err != nil {
			return err
		}

		return accountEvent(ctx, tx, "", "recover", id)
	})
	if err != nil {
		return "", err
	}

	return code, nil
}

func invalidateAccount(ctx context.Context, tx *sql.Tx, id string, disabled bool) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM account_invites WHERE account_id=?", id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE accounts SET disabled=?, version=version+1 WHERE id=?", disabled, id)

	return err
}

func (a *Accounts) SetDisabled(ctx context.Context, actor Account, id string, disabled bool) error {
	return a.write(ctx, func(tx *sql.Tx) error {
		// Only a different active administrator may disable this account.
		// This leaves at least one active administrator after every change.
		if actor.ID == id {
			return ErrConflict
		}
		if err := requireAccountAdmin(ctx, tx, actor); err != nil {
			return err
		}
		target, err := accountByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if target.Disabled == disabled {
			return ErrConflict
		}
		if err = invalidateAccount(ctx, tx, id, disabled); err != nil {
			return err
		}
		action := "enable"
		if disabled {
			action = "disable"
		}

		return accountEvent(ctx, tx, actor.ID, action, id)
	})
}

func verifiedAccountKey(cred webauthn.Credential) bool {
	return len(cred.ID) > 0 && len(cred.PublicKey) > 0 &&
		cred.Flags.UserPresent && cred.Flags.UserVerified && !cred.Authenticator.CloneWarning
}

// Limit the credential records loaded for a single authentication.
const maxAccountKeys = 16

// AddKey accepts a WebAuthn credential after successful registration.
// A pending administrator gets a fresh code for the mandatory backup key.
func (a *Accounts) AddKey(
	ctx context.Context, id, code string, version int64, cred webauthn.Credential,
) (string, error) {
	if code == "" {
		return a.AddKeyDigest(ctx, id, nil, version, cred)
	}
	digest := sha256.Sum256([]byte(code))

	return a.AddKeyDigest(ctx, id, digest[:], version, cred)
}

// AddKeyDigest allows an enrollment ceremony to retain just the digest of
// the invitation between requests. A nil digest is for authenticated users
// adding their own backup key after fresh verification.
func (a *Accounts) AddKeyDigest(
	ctx context.Context, id string, digest []byte, version int64, cred webauthn.Credential,
) (string, error) {
	if !verifiedAccountKey(cred) {
		return "", ErrInvalid
	}
	record, err := json.Marshal(cred)
	if err != nil {
		return "", err
	}
	var next string
	err = a.write(ctx, func(tx *sql.Tx) error {
		user, err := accountByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if user.Disabled || user.Version != version || user.Active() != (digest == nil) {
			return ErrAuthentication
		}
		if len(user.Credentials) >= maxAccountKeys {
			return ErrConflict
		}
		if digest != nil {
			result, err := tx.ExecContext(ctx, `DELETE FROM account_invites WHERE account_id=? AND digest=? AND expires>?`,
				id, digest, time.Now().Unix())
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return ErrAuthentication
			}
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO account_keys(account_id,credential_id,public_key,credential)
            VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, id, cred.ID, cred.PublicKey, record)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrConflict
		}
		if len(user.Credentials)+1 < user.requiredKeys() {
			if next, err = issueEnrollment(ctx, tx, id); err != nil {
				return err
			}
		}

		return accountEvent(ctx, tx, id, "register-key", id)
	})
	if err != nil {
		return "", err
	}

	return next, nil
}

func (a *Accounts) RemoveKey(ctx context.Context, actor Account, keyID []byte) error {
	return a.write(ctx, func(tx *sql.Tx) error {
		user, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if len(user.Credentials) <= user.requiredKeys() {
			return ErrConflict
		}
		id := user.ID
		result, err := tx.ExecContext(ctx, "DELETE FROM account_keys WHERE account_id=? AND credential_id=?", id, keyID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrConflict
		}
		if err = invalidateAccount(ctx, tx, id, false); err != nil {
			return err
		}

		return accountEvent(ctx, tx, id, "revoke-key", id)
	})
}

// UpdateKey rereads the credential under an immediate transaction. An
// overlapping assertion cannot roll back a counter or resurrect a removed key.
// Authenticators that do not implement a counter return zero throughout.
func (a *Accounts) UpdateKey(ctx context.Context, id string, version int64, cred webauthn.Credential) error {
	return a.write(ctx, func(tx *sql.Tx) error {
		user, err := accountByID(ctx, tx, id)
		if err != nil {
			return err
		}
		if !user.Active() || user.Version != version || !verifiedAccountKey(cred) {
			return ErrAuthentication
		}
		for _, previous := range user.Credentials {
			if !bytes.Equal(previous.ID, cred.ID) {
				continue
			}
			current, prior := cred.Authenticator.SignCount, previous.Authenticator.SignCount
			if !bytes.Equal(previous.PublicKey, cred.PublicKey) || previous.Flags.BackupEligible != cred.Flags.BackupEligible ||
				(current <= prior && prior != 0) {
				return ErrAuthentication
			}
			previous.Authenticator.SignCount = current
			previous.Flags = cred.Flags
			record, err := json.Marshal(previous)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "UPDATE account_keys SET credential=? WHERE account_id=? AND credential_id=?",
				record, id, cred.ID)

			return err
		}

		return ErrAuthentication
	})
}
