package migration_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"

	"code.cloudfoundry.org/lager/v3"

	atcdb "github.com/concourse/concourse/v8/atc/db"
	"github.com/concourse/concourse/v8/atc/db/encryption"
	"github.com/concourse/concourse/v8/atc/db/lock"
	"github.com/concourse/concourse/v8/atc/db/migration"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Encryption", func() {
	var (
		err         error
		db          *sql.DB
		lockDB      [lock.FactoryCount]*sql.DB
		lockFactory lock.LockFactory
		fakeLogFunc = func(logger lager.Logger, id lock.LockID) {}
	)

	BeforeEach(func() {
		db, err = sql.Open("pgx", postgresRunner.DataSourceName())
		Expect(err).NotTo(HaveOccurred())

		for i := range lock.FactoryCount {
			lockDB[i], err = sql.Open("pgx", postgresRunner.DataSourceName())
			Expect(err).NotTo(HaveOccurred())
		}
		lockFactory = lock.NewLockFactory(lockDB, fakeLogFunc, fakeLogFunc)
	})

	AfterEach(func() {
		_ = db.Close()
		for _, closer := range lockDB {
			closer.Close()
		}
	})

	Context("embedded columns", func() {
		var key1, key2 *encryption.Key

		BeforeEach(func() {
			key1 = createKey("AES256Key-32Characters1234567890")
			key2 = createKey("AES256Key-32Characters0987654321")
		})

		It("supports keyed migrations to a version before mtls_certs existed", func() {
			const previousVersion = 1791226800
			migrator := migration.NewMigrator(db, lockFactory)
			Expect(migrator.Migrate(key1, nil, previousVersion)).To(Succeed())
			Expect(migrator.Up(key2, key1)).To(Succeed())
			Expect(migrator.Migrate(nil, key2, previousVersion)).To(Succeed())
		})

		It("preserves the certificate pairs and CA when enabling, rotating and removing encryption", func() {
			readCerts := func(newKey, oldKey *encryption.Key) ([][]byte, [][]byte, *x509.CertPool) {
				GinkgoHelper()
				logger := lager.NewLogger("cert-store")
				conn, err := atcdb.Open(logger, "pgx", postgresRunner.DataSourceName(), newKey, oldKey, "test", lockFactory)
				Expect(err).NotTo(HaveOccurred())
				defer conn.Close()

				clients, servers, pool, err := atcdb.NewCertStore(conn, lockFactory, logger).GetCerts()
				Expect(err).NotTo(HaveOccurred())
				Expect(clients).To(HaveLen(1))
				Expect(servers).To(HaveLen(1))
				return clients[0].Certificate, servers[0].Certificate, pool
			}

			client, server, ca := readCerts(nil, nil)
			for _, step := range []struct{ newKey, oldKey *encryption.Key }{
				{key1, nil},
				{key2, key1},
				{nil, key2},
			} {
				gotClient, gotServer, gotCA := readCerts(step.newKey, step.oldKey)
				Expect(gotClient).To(Equal(client))
				Expect(gotServer).To(Equal(server))
				Expect(gotCA.Equal(ca)).To(BeTrue())
			}
		})

		Context("with partially migrated fields", func() {
			var migrator migration.Migrator
			plaintext := encryption.NewNoEncryption()
			data := [4][]byte{{0, 0xff}, {1, 0xfe}, {2, 0xfd}, {3, 0xfc}}

			BeforeEach(func() {
				migrator = migration.NewMigrator(db, lockFactory)
				Expect(migrator.Up(nil, nil)).To(Succeed())
			})

			insertFields := func(strategies [4]encryption.Strategy) [4][]byte {
				GinkgoHelper()
				var fields [4][]byte
				for i, strategy := range strategies {
					encoded, err := encryption.EncryptEmbeddedColumn(strategy, data[i])
					Expect(err).NotTo(HaveOccurred())
					fields[i] = encoded
				}
				_, err := db.Exec(`
					INSERT INTO mtls_certs (client_key, server_key, ca_cert, cert_chain)
					VALUES ($1, $2, $3, $4)
				`, fields[0], fields[1], fields[2], fields[3])
				Expect(err).NotTo(HaveOccurred())
				return fields
			}

			readFields := func() [4][]byte {
				GinkgoHelper()
				var fields [4][]byte
				err := db.QueryRow("SELECT client_key, server_key, ca_cert, cert_chain FROM mtls_certs").
					Scan(&fields[0], &fields[1], &fields[2], &fields[3])
				Expect(err).NotTo(HaveOccurred())
				return fields
			}

			expectFields := func(strategy encryption.Strategy) [4][]byte {
				GinkgoHelper()
				fields := readFields()
				for i, raw := range fields {
					var field encryption.EmbeddedColumn
					Expect(json.Unmarshal(raw, &field)).To(Succeed())
					decoded, err := field.Decrypt(strategy)
					Expect(err).NotTo(HaveOccurred())
					Expect(decoded).To(Equal(data[i]))
				}
				return fields
			}

			It("encrypts only the remaining plaintext fields", func() {
				before := insertFields([4]encryption.Strategy{key1, plaintext, key1, plaintext})
				Expect(migrator.Up(key1, nil)).To(Succeed())
				after := expectFields(key1)
				Expect(after[0]).To(Equal(before[0]))
				Expect(after[2]).To(Equal(before[2]))
			})

			It("decrypts only the remaining encrypted fields", func() {
				insertFields([4]encryption.Strategy{plaintext, key1, plaintext, key1})
				Expect(migrator.Up(nil, key1)).To(Succeed())
				expectFields(plaintext)
			})

			It("rotates old-key and plaintext fields while preserving new-key fields", func() {
				before := insertFields([4]encryption.Strategy{key1, key2, plaintext, key1})
				Expect(migrator.Up(key2, key1)).To(Succeed())
				after := expectFields(key2)
				Expect(after[1]).To(Equal(before[1]))
				Expect(migrator.Up(key2, key1)).To(Succeed())
				Expect(readFields()).To(Equal(after))
			})

			It("rejects an unknown key without changing the row", func() {
				unknown := createKey("AES256Key-32Characters9564567123")
				before := insertFields([4]encryption.Strategy{key1, plaintext, key2, unknown})
				Expect(migrator.Up(key2, key1)).To(MatchError(migration.ErrEncryptedWithUnknownKey))
				Expect(readFields()).To(Equal(before))
			})

			It("reports malformed JSON without changing the row", func() {
				insertFields([4]encryption.Strategy{key1, plaintext, key2, key1})
				_, err := db.Exec("UPDATE mtls_certs SET cert_chain = $1", []byte("{"))
				Expect(err).NotTo(HaveOccurred())
				before := readFields()
				Expect(migrator.Up(key2, key1)).To(MatchError(ContainSubstring("mtls_certs.cert_chain")))
				Expect(readFields()).To(Equal(before))
			})
		})
	})

	Context("starting with unencrypted DB", func() {
		var (
			key *encryption.Key
		)
		BeforeEach(func() {
			key = createKey("AES256Key-32Characters1234567890")
		})

		It("encrypts the database", func() {
			migrator := migration.NewMigrator(db, lockFactory)

			err := migrator.Up(nil, nil)
			Expect(err).ToNot(HaveOccurred())

			insertIntoEncryptedColumn(db, encryption.NewNoEncryption(), "test")

			err = migrator.Up(key, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(isEncryptedWith(db, key, "test")).To(BeTrue())
		})
	})

	Context("starting with encrypted DB", func() {
		var (
			key1 *encryption.Key
			key2 *encryption.Key
		)

		BeforeEach(func() {
			key1 = createKey("AES256Key-32Characters1234567890")
			key2 = createKey("AES256Key-32Characters0987654321")
		})

		Context("removing the encryption key", func() {
			It("decrypts the database", func() {
				migrator := migration.NewMigrator(db, lockFactory)

				err := migrator.Up(key1, nil)
				Expect(err).ToNot(HaveOccurred())

				insertIntoEncryptedColumn(db, key1, "test")

				err = migrator.Up(nil, key1)
				Expect(err).NotTo(HaveOccurred())
				Expect(isEncryptedWith(db, encryption.NewNoEncryption(), "test")).To(BeTrue())
			})
		})

		Context("rotating the encryption key", func() {
			It("re-encrypts the database with the new key", func() {
				migrator := migration.NewMigrator(db, lockFactory)

				err := migrator.Up(key2, nil)
				Expect(err).ToNot(HaveOccurred())

				insertIntoEncryptedColumn(db, key2, "test")

				err = migrator.Up(key1, key2)
				Expect(err).NotTo(HaveOccurred())
				Expect(isEncryptedWith(db, key1, "test")).To(BeTrue())
			})

			It("rotates the key while doing a migration", func() {
				migrator := migration.NewMigrator(db, lockFactory)

				// do all the necessary schema migrations to this particular version
				err = migrator.Migrate(nil, nil, 1513895878)
				Expect(err).ToNot(HaveOccurred())

				insertIntoEncryptedColumnLegacy(db, key1, "test")

				// the migration after this one, 1516643303 needs to re-encrypt the auth column
				err := migrator.Up(key2, key1)
				Expect(err).NotTo(HaveOccurred())
				Expect(isEncryptedWith(db, key2, "test")).To(BeTrue())
			})
		})
	})

	Context("starting with partially encrypted DB", func() {
		var (
			key1     *encryption.Key
			key2     *encryption.Key
			migrator migration.Migrator
		)

		BeforeEach(func() {
			key1 = createKey("AES256Key-32Characters1234567890")
			key2 = createKey("AES256Key-32Characters0987654321")
			migrator = migration.NewMigrator(db, lockFactory)

			err := migrator.Up(nil, nil)
			Expect(err).ToNot(HaveOccurred())

			insertIntoEncryptedColumn(db, encryption.NewNoEncryption(), "row1")
			insertIntoEncryptedColumn(db, key1, "row2")
		})

		Context("adding the encryption key", func() {
			It("encrypts the database", func() {
				err = migrator.Up(key1, nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(isEncryptedWith(db, key1, "row1")).To(BeTrue())
				Expect(isEncryptedWith(db, key1, "row2")).To(BeTrue())
			})
		})

		Context("removing the encryption key", func() {
			It("decrypts the database", func() {
				err = migrator.Up(nil, key1)
				Expect(err).NotTo(HaveOccurred())
				Expect(isEncryptedWith(db, encryption.NewNoEncryption(), "row1")).To(BeTrue())
				Expect(isEncryptedWith(db, encryption.NewNoEncryption(), "row2")).To(BeTrue())
			})
		})

		Context("rotating the encryption key", func() {
			It("re-encrypts the database with the new key", func() {
				err = migrator.Up(key2, key1)

				Expect(err).NotTo(HaveOccurred())
				Expect(isEncryptedWith(db, key2, "row1")).To(BeTrue())
				Expect(isEncryptedWith(db, key2, "row2")).To(BeTrue())
			})
		})

		Context("rotating to the same key", func() {
			It("doesn't break", func() {
				err = migrator.Up(key1, key1)

				Expect(err).NotTo(HaveOccurred())
				Expect(isEncryptedWith(db, key1, "row1")).To(BeTrue())
				Expect(isEncryptedWith(db, key1, "row2")).To(BeTrue())
			})
		})
	})
})

// used to test database versions before the column got renamed
func insertIntoEncryptedColumnLegacy(db *sql.DB, strategy encryption.Strategy, name string) {
	ciphertext, nonce, err := strategy.Encrypt([]byte("{}"))
	Expect(err).ToNot(HaveOccurred())
	var teamID int
	err = db.QueryRow(`INSERT INTO teams(name, auth, nonce) VALUES($1, $2, $3) RETURNING id`, name, ciphertext, nonce).Scan(&teamID)
	Expect(err).ToNot(HaveOccurred())

	_, err = db.Exec(fmt.Sprintf(`CREATE TABLE team_build_events_%d () INHERITS (build_events)`, teamID))
	Expect(err).ToNot(HaveOccurred())
}

func insertIntoEncryptedColumn(db *sql.DB, strategy encryption.Strategy, name string) {
	ciphertext, nonce, err := strategy.Encrypt([]byte("{}"))
	Expect(err).ToNot(HaveOccurred())
	_, err = db.Exec(`INSERT INTO teams(name, legacy_auth, nonce) VALUES($1, $2, $3)`, name, ciphertext, nonce)
	Expect(err).ToNot(HaveOccurred())
}

func isEncryptedWith(db *sql.DB, strategy encryption.Strategy, name string) bool {
	var (
		ciphertext string
		nonce      *string
	)
	row := db.QueryRow(`SELECT legacy_auth, nonce FROM teams WHERE name = $1`, name)
	err := row.Scan(&ciphertext, &nonce)
	Expect(err).ToNot(HaveOccurred())

	_, err = strategy.Decrypt(ciphertext, nonce)
	return err == nil
}

// createKey generates an encryption.Key from a 32 characters key
func createKey(key string) *encryption.Key {
	k := []byte(key)

	block, err := aes.NewCipher(k)
	Expect(err).ToNot(HaveOccurred())

	aesgcm, err := cipher.NewGCM(block)
	Expect(err).ToNot(HaveOccurred())

	return encryption.NewKey(aesgcm)
}
