package secret

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/internal/tenant"
)

// MaxValueBytes is the largest value of a db secret.
const MaxValueBytes = 64 << 10

// rekeyBatch is how many values one transaction of a rekey re-encrypts.
const rekeyBatch = 100

// ErrBackendOff is a write to the db backend of a core without CHARTER_SECRETS_KEY.
var ErrBackendOff = errors.New("the db backend is off: set CHARTER_SECRETS_KEY")

// ErrNoOldKey is a rekey with values under a key the core does not have.
var ErrNoOldKey = errors.New("values are encrypted with another key: set it in CHARTER_SECRETS_KEY_OLD")

// Values is the db backend: values of secrets in the database of the core, AES-256-GCM under the master
// key, the name of the secret as associated data. A value never leaves it but to a reader of the store.
type Values struct {
	pool     *pgxpool.Pool
	key, old cipher.AEAD
	keyID    string
	oldID    string
}

// KeyID is the id of a master key: the first 8 bytes of its sha256, hex.
func KeyID(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:8])
}

func aead(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// NewValues returns the db backend with the master key and, during a rekey, the old one. A nil key
// returns nil: the backend is off.
func NewValues(pool *pgxpool.Pool, key, old []byte) (*Values, error) {
	if key == nil {
		return nil, nil
	}
	v := &Values{pool: pool, keyID: KeyID(key)}
	var err error
	if v.key, err = aead(key); err != nil {
		return nil, err
	}
	if old != nil {
		if v.old, err = aead(old); err != nil {
			return nil, err
		}
		v.oldID = KeyID(old)
	}
	return v, nil
}

// seal encrypts a value under the master key.
func (v *Values) seal(name, value string) (nonce, ct []byte, err error) {
	nonce = make([]byte, v.key.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, v.key.Seal(nil, nonce, []byte(value), []byte(name)), nil
}

// open decrypts a value with the key its key_id names.
func (v *Values) open(name, keyID string, nonce, ct []byte) (string, error) {
	var a cipher.AEAD
	switch keyID {
	case v.keyID:
		a = v.key
	case v.oldID:
		a = v.old
	}
	if a == nil {
		return "", fmt.Errorf("db:%s is encrypted with a key the core does not have (key_id %s)", name, keyID)
	}
	pt, err := a.Open(nil, nonce, ct, []byte(name))
	if err != nil {
		return "", fmt.Errorf("db:%s cannot be decrypted", name)
	}
	return string(pt), nil
}

// Read reads db:NAME; no row is no value.
func (v *Values) Read(ctx context.Context, r Ref) (string, error) {
	val, _, err := v.ReadOrg(ctx, r)
	return val, err
}

// ReadOrg is Read with the organization of the value: uuid.Nil for a value of the installation.
func (v *Values) ReadOrg(ctx context.Context, r Ref) (string, uuid.UUID, error) {
	var keyID string
	var nonce, ct []byte
	// a value of the installation or of the organization of the work (any of them over every
	// organization): the values are read over every organization, the condition keeps the line
	var org *uuid.UUID
	if o := tenant.Org(ctx); o != uuid.Nil {
		org = &o
	}
	var of *uuid.UUID
	err := v.pool.QueryRow(tenant.System(ctx, tenant.Installation), `SELECT key_id, nonce, ciphertext, org_id FROM secret_values
		WHERE name = $1 AND ($2::uuid IS NULL OR org_id IS NULL OR org_id = $2)
		ORDER BY org_id NULLS LAST LIMIT 1`, r.Path, org).Scan(&keyID, &nonce, &ct, &of)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", uuid.Nil, ErrNoValue
	}
	if err != nil {
		return "", uuid.Nil, errors.New("db: the database cannot be read")
	}
	val, err := v.open(r.Path, keyID, nonce, ct)
	if of == nil {
		return val, uuid.Nil, err
	}
	return val, *of, err
}

// Set writes a value in the transaction: the caller writes the audit and bumps values_generation.
func (v *Values) Set(ctx context.Context, tx pgx.Tx, name, value, by string) error {
	if v == nil {
		return ErrBackendOff
	}
	nonce, ct, err := v.seal(name, value)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO secret_values (name, key_id, nonce, ciphertext, set_by, set_at) VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT (name, org_id) DO UPDATE SET key_id = $2, nonce = $3, ciphertext = $4, set_by = $5, set_at = now()`,
		name, v.keyID, nonce, ct, by)
	return err
}

// Rekey re-encrypts the values under the old key with the master key, in batches of their own
// transactions. Values under a key the core has neither of are counted as remaining.
func (v *Values) Rekey(ctx context.Context) (rekeyed, remaining int, err error) {
	if v == nil {
		return 0, 0, ErrBackendOff
	}
	ctx = tenant.System(ctx, tenant.Installation) // the values of every organization
	var stale int
	if err := v.pool.QueryRow(ctx, `SELECT count(*) FROM secret_values WHERE key_id <> $1`, v.keyID).Scan(&stale); err != nil {
		return 0, 0, err
	}
	if stale > 0 && v.old == nil {
		return 0, stale, ErrNoOldKey
	}
	for {
		n, err := v.rekeyBatch(ctx)
		rekeyed += n
		if err != nil {
			return rekeyed, 0, err
		}
		if n < rekeyBatch {
			break
		}
	}
	err = v.pool.QueryRow(ctx, `SELECT count(*) FROM secret_values WHERE key_id <> $1`, v.keyID).Scan(&remaining)
	return rekeyed, remaining, err
}

func (v *Values) rekeyBatch(ctx context.Context) (int, error) {
	tx, err := v.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT name, nonce, ciphertext FROM secret_values WHERE key_id = $1
		ORDER BY name LIMIT $2 FOR UPDATE SKIP LOCKED`, v.oldID, rekeyBatch)
	if err != nil {
		return 0, err
	}
	type row struct {
		name      string
		nonce, ct []byte
	}
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.name, &r.nonce, &r.ct); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, r := range batch {
		pt, err := v.open(r.name, v.oldID, r.nonce, r.ct)
		if err != nil {
			return 0, err
		}
		nonce, ct, err := v.seal(r.name, pt)
		if err != nil {
			return 0, err
		}
		// set_by and set_at stay: the value is the same, only its encryption changes
		if _, err := tx.Exec(ctx, `UPDATE secret_values SET key_id = $2, nonce = $3, ciphertext = $4 WHERE name = $1`,
			r.name, v.keyID, nonce, ct); err != nil {
			return 0, err
		}
	}
	return len(batch), tx.Commit(ctx)
}

// ValueMeta is what the core tells of a stored value: who set it and when, never the value.
type ValueMeta struct {
	Name  string    `json:"name"`
	SetBy string    `json:"set_by"`
	SetAt time.Time `json:"set_at"`
	KeyID string    `json:"key_id"`
}

// ListValues lists the stored values without them; it works without the master key.
func ListValues(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}) ([]ValueMeta, error) {
	rows, err := q.Query(ctx, `SELECT name, set_by, set_at, key_id FROM secret_values ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ValueMeta
	for rows.Next() {
		var m ValueMeta
		if err := rows.Scan(&m.Name, &m.SetBy, &m.SetAt, &m.KeyID); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
