package migration

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"code.cloudfoundry.org/lager/v3"
	sq "github.com/Masterminds/squirrel"
	"github.com/concourse/concourse/v8/atc/db/encryption"
	"github.com/jackc/pgx/v5"
)

var encryptedColumns = []encryptedColumn{
	{"teams", "legacy_auth", "id"},
	{"resources", "config", "id"},
	{"jobs", "config", "id"},
	{"resource_types", "config", "id"},
	{"prototypes", "config", "id"},
	{"builds", "private_plan", "id"},
	{"cert_cache", "cert", "domain"},
	{"pipelines", "var_sources", "id"},
}

type encryptedColumn struct {
	Table      string
	Column     string
	PrimaryKey string
}

// Columns in these tables contain a JSON object of type
// encryption.EmbeddedColumn. The Data and Nonce are both stored in the JSON
// object.
var encryptedEmbeddedColumns = []encryptedEmbeddedColumn{
	{"mtls_certs", []string{"client_key", "server_key", "ca_cert", "cert_chain"}, "id"},
}

type encryptedEmbeddedColumn struct {
	Table      string
	Columns    []string
	PrimaryKey string
}

func (m migrator) migrateEmbeddedColumns(newKey, oldKey *encryption.Key) error {
	for _, ec := range encryptedEmbeddedColumns {
		if err := m.migrateEmbeddedTable(ec, newKey, oldKey); err != nil {
			return err
		}
	}
	return nil
}

func (m migrator) migrateEmbeddedTable(ec encryptedEmbeddedColumn, newKey, oldKey *encryption.Key) error {
	table := pgx.Identifier{ec.Table}.Sanitize()
	exists, err := checkTableExist(m.db, table)
	if err != nil {
		return err
	}

	if !exists {
		return nil
	}

	pk := pgx.Identifier{ec.PrimaryKey}.Sanitize()
	columns := make([]string, len(ec.Columns))
	var primaryKey any
	fields := make([][]byte, len(ec.Columns))
	dest := []any{&primaryKey}
	for i, column := range ec.Columns {
		columns[i] = pgx.Identifier{column}.Sanitize()
		dest = append(dest, &fields[i])
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar).RunWith(m.db)
	rows, err := psql.Select(pk).Columns(columns...).From(table).Query()
	if err != nil {
		return err
	}
	defer rows.Close()

	// Finish reading before issuing updates so a single connection suffices.
	var updates []sq.UpdateBuilder
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}

		update := psql.Update(table)
		changed := false
		for i, raw := range fields {
			updated, err := migrateEmbeddedColumn(raw, newKey, oldKey)
			if err != nil {
				return fmt.Errorf("migrate %s.%s for %s %v: %w", ec.Table, ec.Columns[i], ec.PrimaryKey, primaryKey, err)
			}
			if updated != nil {
				update = update.Set(columns[i], updated)
				changed = true
			}
		}
		if changed {
			updates = append(updates, update.Where(sq.Eq{pk: primaryKey}))
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, update := range updates {
		if _, err := update.Exec(); err != nil {
			return err
		}
	}
	return nil
}

// Each column has its own nonce. A nil result leaves the stored value untouched.
func migrateEmbeddedColumn(raw []byte, newKey, oldKey *encryption.Key) ([]byte, error) {
	if raw == nil {
		return nil, nil
	}

	var field encryption.EmbeddedColumn
	if err := json.Unmarshal(raw, &field); err != nil {
		return nil, err
	}
	if field.Nonce == nil {
		if newKey == nil {
			return nil, nil
		}
		return encryption.EncryptEmbeddedColumn(newKey, field.Data)
	}
	if oldKey == nil {
		return nil, nil
	}

	plaintext, err := field.Decrypt(oldKey)
	if err != nil {
		if newKey == nil {
			return nil, err
		}
		if _, err := field.Decrypt(newKey); err != nil {
			return nil, ErrEncryptedWithUnknownKey
		}
		return nil, nil
	}
	if newKey == nil {
		return encryption.EncryptEmbeddedColumn(encryption.NewNoEncryption(), plaintext)
	}
	return encryption.EncryptEmbeddedColumn(newKey, plaintext)
}

func (m migrator) encryptPlaintext(key *encryption.Key) error {
	logger := m.logger.Session("encrypt")
	for _, ec := range encryptedColumns {
		rows, err := m.db.Query(`
			SELECT ` + ec.PrimaryKey + `, ` + ec.Column + `
			FROM ` + ec.Table + `
			WHERE nonce IS NULL
			AND ` + ec.Column + ` IS NOT NULL
		`)
		if err != nil {
			return err
		}

		tLog := logger.Session("table", lager.Data{
			"table": ec.Table,
		})

		encryptedRows := 0

		for rows.Next() {
			var (
				primaryKey any
				val        sql.NullString
			)

			err := rows.Scan(&primaryKey, &val)
			if err != nil {
				tLog.Error("failed-to-scan", err)
				return err
			}

			if !val.Valid {
				continue
			}

			rLog := tLog.Session("row", lager.Data{
				"primary-key": primaryKey,
			})

			encrypted, nonce, err := key.Encrypt([]byte(val.String))
			if err != nil {
				rLog.Error("failed-to-encrypt", err)
				return err
			}

			_, err = m.db.Exec(`
				UPDATE `+ec.Table+`
				SET `+ec.Column+` = $1, nonce = $2
				WHERE `+ec.PrimaryKey+` = $3
			`, encrypted, nonce, primaryKey)
			if err != nil {
				rLog.Error("failed-to-update", err)
				return err
			}

			encryptedRows++
		}

		if encryptedRows > 0 {
			tLog.Info("encrypted-existing-plaintext-data", lager.Data{
				"rows": encryptedRows,
			})
		}

		err = rows.Err()
		if err != nil {
			return err
		}
	}

	return nil
}

func (m migrator) decryptToPlaintext(oldKey *encryption.Key) error {
	logger := m.logger.Session("decrypt")
	for _, ec := range encryptedColumns {
		rows, err := m.db.Query(`
			SELECT ` + ec.PrimaryKey + `, nonce, ` + ec.Column + `
			FROM ` + ec.Table + `
			WHERE nonce IS NOT NULL
		`)
		if err != nil {
			return err
		}

		tLog := logger.Session("table", lager.Data{
			"table": ec.Table,
		})

		decryptedRows := 0

		for rows.Next() {
			var (
				primaryKey any
				val, nonce string
			)

			err := rows.Scan(&primaryKey, &nonce, &val)
			if err != nil {
				tLog.Error("failed-to-scan", err)
				return err
			}

			rLog := tLog.Session("row", lager.Data{
				"primary-key": primaryKey,
			})

			decrypted, err := oldKey.Decrypt(val, &nonce)
			if err != nil {
				rLog.Error("failed-to-decrypt", err)
				return err
			}

			_, err = m.db.Exec(`
				UPDATE `+ec.Table+`
				SET `+ec.Column+` = $1, nonce = NULL
				WHERE `+ec.PrimaryKey+` = $2
			`, decrypted, primaryKey)
			if err != nil {
				rLog.Error("failed-to-update", err)
				return err
			}

			decryptedRows++
		}

		if decryptedRows > 0 {
			tLog.Info("decrypted-existing-encrypted-data", lager.Data{
				"rows": decryptedRows,
			})
		}

		err = rows.Err()
		if err != nil {
			return err
		}
	}

	return nil
}

var ErrEncryptedWithUnknownKey = errors.New("row encrypted with neither old nor new key")

func (m migrator) encryptWithNewKey(newKey *encryption.Key, oldKey *encryption.Key) error {
	logger := m.logger.Session("rotate")
	for _, ec := range encryptedColumns {
		rows, err := m.db.Query(`
			SELECT ` + ec.PrimaryKey + `, nonce, ` + ec.Column + `
			FROM ` + ec.Table + `
			WHERE nonce IS NOT NULL
		`)
		if err != nil {
			return err
		}

		tLog := logger.Session("table", lager.Data{
			"table": ec.Table,
		})

		encryptedRows := 0

		for rows.Next() {
			var (
				primaryKey any
				val, nonce string
			)

			err := rows.Scan(&primaryKey, &nonce, &val)
			if err != nil {
				tLog.Error("failed-to-scan", err)
				return err
			}

			rLog := tLog.Session("row", lager.Data{
				"primary-key": primaryKey,
			})

			decrypted, err := oldKey.Decrypt(val, &nonce)
			if err != nil {
				_, err = newKey.Decrypt(val, &nonce)
				if err == nil {
					rLog.Debug("already-encrypted-with-new-key")
					continue
				}

				logger.Error("failed-to-decrypt-with-either-key", err)
				return ErrEncryptedWithUnknownKey
			}

			encrypted, newNonce, err := newKey.Encrypt(decrypted)
			if err != nil {
				rLog.Error("failed-to-encrypt", err)
				return err
			}

			_, err = m.db.Exec(`
				UPDATE `+ec.Table+`
				SET `+ec.Column+` = $1, nonce = $2
				WHERE `+ec.PrimaryKey+` = $3
			`, encrypted, newNonce, primaryKey)
			if err != nil {
				rLog.Error("failed-to-update", err)
				return err
			}

			encryptedRows++
		}

		if encryptedRows > 0 {
			tLog.Info("re-encrypted-existing-encrypted-data", lager.Data{
				"rows": encryptedRows,
			})
		}

		err = rows.Err()
		if err != nil {
			return err
		}
	}

	return nil
}
