package store

import (
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Versioned data migrations.
//
// AutoMigrate creates tables and adds columns, but it never renames or drops
// a column, changes a type, or fixes data. Those steps go here: each runs once
// per database, in version order, inside its own transaction, and is
// recorded in schema_migrations. On PostgreSQL a transaction-scoped advisory
// lock serialises panel instances that start at the same time; SQLite has a
// single writer already.
//
// Adding a step: append to migrations with the next version number, never
// renumber or edit a step that shipped, and make Up safe on both SQLite and
// PostgreSQL. If the step depends on what the schema looked like before
// AutoMigrate ran (a column that did not exist yet), read it in Probe.
//
// schema_migrations is not part of backups: restoring a backup brings back
// data, not the record of which fixes ran, so a step must also be correct for
// data restored from a backup taken before it (or the restore path must
// apply it).

// SchemaMigration records a migration that ran.
type SchemaMigration struct {
	Version   int       `gorm:"primaryKey;autoIncrement:false" json:"version"`
	Name      string    `gorm:"size:100" json:"name"`
	AppliedAt time.Time `json:"appliedAt"`
}

// Migration is one numbered step.
type Migration struct {
	Version int
	Name    string
	// Probe, when set, runs before AutoMigrate; its result is passed to Up.
	Probe func(db *gorm.DB) any
	// Up runs inside a transaction.
	Up func(tx *gorm.DB, probe any) error
}

// migrations is the ordered list of every step. Never reorder or edit one
// that has shipped.
var migrations = []Migration{
	{
		Version: 1,
		Name:    "mark shop accounts as self-service",
		// Accounts the shop made before the self_service mark existed are
		// recognised by their remark. Only when the column is new: later the
		// mark belongs to the admin.
		Probe: func(db *gorm.DB) any {
			return db.Migrator().HasTable(&User{}) && !db.Migrator().HasColumn(&User{}, "self_service")
		},
		Up: func(tx *gorm.DB, probe any) error {
			if added, _ := probe.(bool); !added {
				return nil
			}
			return tx.Model(&User{}).Where("remark LIKE ? OR remark LIKE ?", "Telegram 购买 %", "网页购买 %").Update("self_service", true).Error
		},
	},
	{
		Version: 2,
		Name:    "keep typed-in CDN preferred domains",
		// Domains already in a profile's list were typed in by hand (sources
		// gave IPs only): pin them so automatic updates keep them.
		Probe: func(db *gorm.DB) any {
			return db.Migrator().HasTable(&CDNProfile{}) && !db.Migrator().HasColumn(&CDNProfile{}, "pinned_hosts")
		},
		Up: func(tx *gorm.DB, probe any) error {
			if added, _ := probe.(bool); !added {
				return nil
			}
			var ps []CDNProfile
			if err := tx.Find(&ps).Error; err != nil {
				return err
			}
			for _, p := range ps {
				hosts := []string{}
				for _, a := range p.PreferredIPs.V {
					if net.ParseIP(a) == nil {
						hosts = append(hosts, a)
					}
				}
				if err := tx.Model(&CDNProfile{}).Where("id = ?", p.ID).Update("pinned_hosts", NewJSON(hosts)).Error; err != nil {
					return err
				}
			}
			return nil
		},
	},
	{
		Version: 3,
		Name:    "backfill forward entitlement source from plan",
		// Users already holding a plan's forwarding terms are plan-managed;
		// users with terms but no plan keep "" (source unknown, an admin
		// may claim the grant later). Only the marker is filled — no
		// entitlement value changes. Safe on restored backups: it only
		// touches rows whose source is still empty.
		Up: func(tx *gorm.DB, probe any) error {
			return tx.Model(&User{}).
				Where("fwd_source = '' AND fwd_max > 0 AND plan_id <> ''").
				Update("fwd_source", "plan").Error
		},
	},
	{
		Version: 4,
		Name:    "traffic tables gain the inbound dimension in their primary key",
		// TrafficHourly / TrafficDaily / TrafficInbox gained InboundID
		// as a fourth primary-key column (OpenVPN per-inbound metering).
		// AutoMigrate adds the column but never widens an existing
		// primary key, and the settlement upserts conflict on the full
		// key — so a database whose tables predate the column needs its
		// keys rebuilt here, with every existing row kept and attributed
		// to "" (unattributed). Fresh databases and databases restored
		// from a post-migration backup already have the column (Probe
		// false) and skip the rebuild.
		Probe: func(db *gorm.DB) any {
			need := map[string]bool{}
			for table, model := range map[string]any{
				"traffic_hourlies": &TrafficHourly{},
				"traffic_dailies":  &TrafficDaily{},
				"traffic_inboxes":  &TrafficInbox{},
			} {
				need[table] = db.Migrator().HasTable(model) && !db.Migrator().HasColumn(model, "InboundID")
			}
			return need
		},
		Up: func(tx *gorm.DB, probe any) error {
			need, _ := probe.(map[string]bool)
			for _, table := range []string{"traffic_hourlies", "traffic_dailies", "traffic_inboxes"} {
				if !need[table] {
					continue
				}
				if err := rebuildTrafficPK(tx, table); err != nil {
					return fmt.Errorf("rebuild %s primary key: %w", table, err)
				}
			}
			return nil
		},
	},
	{
		Version: 5,
		Name:    "ovpn static ip rows gain the device dimension in their primary key",
		// OVPNStaticIP gained DeviceID as the middle primary-key
		// column (design openvpn-devices). AutoMigrate adds the
		// column but never widens an existing primary key, and the
		// panel addresses rows by the full key — so a database whose
		// table predates the column needs its key rebuilt here, with
		// every existing row kept and attributed to "" (the default
		// device). Fresh databases and databases restored from a
		// post-migration backup already have the column (Probe
		// false) and skip the rebuild.
		Probe: func(db *gorm.DB) any {
			return db.Migrator().HasTable(&OVPNStaticIP{}) && !db.Migrator().HasColumn(&OVPNStaticIP{}, "DeviceID")
		},
		Up: func(tx *gorm.DB, probe any) error {
			if need, _ := probe.(bool); !need {
				return nil
			}
			return rebuildOVPNStaticIPPK(tx)
		},
	},
	{
		Version: 6,
		Name:    "grandfather existing e-mail addresses as verified",
		// User.EmailVerified is new: before it, every stored address
		// could locate its account for e-mail sign-in and password
		// reset, whatever path wrote it (mail registration, bind,
		// SSO, admin assignment — and the unverified optional
		// address of password registration, which is the hole this
		// column closes for new registrations). Provenance is not
		// recorded, so existing addresses are grandfathered
		// verified: nobody who signs in by e-mail today is locked
		// out by the upgrade. Only when the column is new — a
		// database that already has it keeps its values, and fresh
		// databases have no rows to fill. Restoring a pre-column
		// backup applies the same rule at import time (backupfmt),
		// because schema_migrations does not travel with backups.
		Probe: func(db *gorm.DB) any {
			return db.Migrator().HasTable(&User{}) && !db.Migrator().HasColumn(&User{}, "email_verified")
		},
		Up: func(tx *gorm.DB, probe any) error {
			if added, _ := probe.(bool); !added {
				return nil
			}
			return tx.Model(&User{}).Where("email <> ''").Update("email_verified", true).Error
		},
	},
}

// trafficPKRebuild describes one traffic table whose primary key gains
// inbound_id (migration 4): the full key, every column (for the SQLite
// copy), the replacement table definition (SQLite rebuilds the table;
// PostgreSQL only swaps the constraint), and the secondary index to
// recreate after a rebuild.
type trafficPKRebuild struct {
	keyCols string // full primary key, in order
	columns string // every column, for INSERT ... SELECT
	create  string // CREATE TABLE for the replacement (SQLite)
	index   string // secondary index DDL, "" when none
}

var trafficPKRebuilds = map[string]trafficPKRebuild{
	"traffic_hourlies": {
		keyCols: "user_id, node_id, hour, inbound_id",
		columns: "user_id, node_id, hour, inbound_id, up, down, raw_recorded, raw_up, raw_down, recorded_up, recorded_down, account_up, account_down, rate_min, rate_max",
		create:  "CREATE TABLE `traffic_hourlies_new` (`user_id` text,`node_id` text,`hour` datetime,`inbound_id` text NOT NULL DEFAULT '',`up` integer,`down` integer,`raw_recorded` numeric NOT NULL DEFAULT false,`raw_up` integer NOT NULL DEFAULT 0,`raw_down` integer NOT NULL DEFAULT 0,`recorded_up` integer NOT NULL DEFAULT 0,`recorded_down` integer NOT NULL DEFAULT 0,`account_up` integer NOT NULL DEFAULT 0,`account_down` integer NOT NULL DEFAULT 0,`rate_min` real NOT NULL DEFAULT 0,`rate_max` real NOT NULL DEFAULT 0,PRIMARY KEY (`user_id`,`node_id`,`hour`,`inbound_id`))",
		index:   "CREATE INDEX `idx_traffic_hourlies_hour` ON `traffic_hourlies`(`hour`)",
	},
	"traffic_dailies": {
		keyCols: "user_id, node_id, day, inbound_id",
		columns: "user_id, node_id, day, inbound_id, up, down",
		create:  "CREATE TABLE `traffic_dailies_new` (`user_id` text,`node_id` text,`day` text,`inbound_id` text NOT NULL DEFAULT '',`up` integer,`down` integer,PRIMARY KEY (`user_id`,`node_id`,`day`,`inbound_id`))",
		index:   "CREATE INDEX `idx_traffic_dailies_day` ON `traffic_dailies`(`day`)",
	},
	"traffic_inboxes": {
		keyCols: "node_id, user_id, inbound_id",
		columns: "node_id, user_id, inbound_id, up, down",
		create:  "CREATE TABLE `traffic_inboxes_new` (`node_id` text,`user_id` text,`inbound_id` text NOT NULL DEFAULT '',`up` integer NOT NULL DEFAULT 0,`down` integer NOT NULL DEFAULT 0,PRIMARY KEY (`node_id`,`user_id`,`inbound_id`))",
	},
}

// rebuildTrafficPK widens one traffic table's primary key with
// inbound_id, keeping every row (AutoMigrate has already added the
// column, filled with the ” default). PostgreSQL swaps the constraint
// in place; SQLite has no ALTER for primary keys, so the table is
// rebuilt: copy into a replacement, drop, rename, recreate the index.
func rebuildTrafficPK(tx *gorm.DB, table string) error {
	spec, ok := trafficPKRebuilds[table]
	if !ok {
		return fmt.Errorf("no rebuild spec for %s", table)
	}
	if tx.Dialector.Name() == "postgres" {
		for _, stmt := range []string{
			"ALTER TABLE " + table + " ALTER COLUMN inbound_id SET DEFAULT ''",
			"UPDATE " + table + " SET inbound_id = '' WHERE inbound_id IS NULL",
			"ALTER TABLE " + table + " ALTER COLUMN inbound_id SET NOT NULL",
			"ALTER TABLE " + table + " DROP CONSTRAINT " + table + "_pkey",
			"ALTER TABLE " + table + " ADD PRIMARY KEY (" + spec.keyCols + ")",
		} {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}
	for _, stmt := range []string{
		spec.create,
		"INSERT INTO " + table + "_new (" + spec.columns + ") SELECT " + spec.columns + " FROM " + table,
		"DROP TABLE " + table,
		"ALTER TABLE " + table + "_new RENAME TO " + table,
	} {
		if err := tx.Exec(stmt).Error; err != nil {
			return err
		}
	}
	if spec.index != "" {
		if err := tx.Exec(spec.index).Error; err != nil {
			return err
		}
	}
	return nil
}

// rebuildOVPNStaticIPPK widens the ovpn_static_ips primary key with
// device_id (migration 5), keeping every row (AutoMigrate has already
// added the column, filled with the ” default — the default device).
// PostgreSQL swaps the constraint in place; SQLite has no ALTER for
// primary keys, so the table is rebuilt: copy into a replacement,
// drop, rename, recreate the index. Same shape as rebuildTrafficPK.
func rebuildOVPNStaticIPPK(tx *gorm.DB) error {
	const table = "ovpn_static_ips"
	const columns = "user_id, device_id, inbound_id, ip, subnets, push_routes, push_dns, created_at"
	if tx.Dialector.Name() == "postgres" {
		for _, stmt := range []string{
			"ALTER TABLE " + table + " ALTER COLUMN device_id SET DEFAULT ''",
			"UPDATE " + table + " SET device_id = '' WHERE device_id IS NULL",
			"ALTER TABLE " + table + " ALTER COLUMN device_id SET NOT NULL",
			"ALTER TABLE " + table + " DROP CONSTRAINT " + table + "_pkey",
			"ALTER TABLE " + table + " ADD PRIMARY KEY (user_id, device_id, inbound_id)",
		} {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		return nil
	}
	for _, stmt := range []string{
		"CREATE TABLE `ovpn_static_ips_new` (`user_id` text,`device_id` text NOT NULL DEFAULT '',`inbound_id` text,`ip` text,`subnets` text,`push_routes` text,`push_dns` text,`created_at` datetime,PRIMARY KEY (`user_id`,`device_id`,`inbound_id`))",
		"INSERT INTO " + table + "_new (" + columns + ") SELECT " + columns + " FROM " + table,
		"DROP TABLE " + table,
		"ALTER TABLE " + table + "_new RENAME TO " + table,
		"CREATE INDEX `idx_ovpn_static_ips_inbound_id` ON `ovpn_static_ips`(`inbound_id`)",
	} {
		if err := tx.Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}

// migrationLock is the PostgreSQL advisory lock key ("polaris" in ASCII).
const migrationLock = 0x706f6c61726973

// probeMigrations runs every Probe before AutoMigrate.
func probeMigrations(db *gorm.DB, ms []Migration) map[int]any {
	out := map[int]any{}
	for _, m := range ms {
		if m.Probe != nil {
			out[m.Version] = m.Probe(db)
		}
	}
	return out
}

// runMigrations applies the steps that have not run yet.
func runMigrations(db *gorm.DB, ms []Migration, probes map[int]any) error {
	if err := checkMigrations(ms); err != nil {
		return err
	}
	if err := db.AutoMigrate(&SchemaMigration{}); err != nil {
		return err
	}
	for _, m := range ms {
		err := db.Transaction(func(tx *gorm.DB) error {
			if tx.Dialector.Name() == "postgres" {
				if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", migrationLock).Error; err != nil {
					return err
				}
			}
			var n int64
			if err := tx.Model(&SchemaMigration{}).Where("version = ?", m.Version).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				return nil // already applied, perhaps by another instance
			}
			if err := m.Up(tx, probes[m.Version]); err != nil {
				return err
			}
			return tx.Create(&SchemaMigration{Version: m.Version, Name: m.Name, AppliedAt: time.Now().UTC()}).Error
		})
		if err != nil {
			return fmt.Errorf("migration %d (%s): %w", m.Version, m.Name, err)
		}
	}
	return nil
}

// checkMigrations rejects a list that is not strictly increasing from 1.
func checkMigrations(ms []Migration) error {
	for i, m := range ms {
		if m.Version != i+1 || m.Up == nil || m.Name == "" {
			return fmt.Errorf("migration list broken at position %d (version %d)", i, m.Version)
		}
	}
	return nil
}

// AppliedMigrations lists what ran, oldest first, for diagnostics.
func AppliedMigrations(db *gorm.DB) ([]SchemaMigration, error) {
	var out []SchemaMigration
	err := db.Order("version").Find(&out).Error
	return out, err
}

// LatestMigration is the newest version this build knows.
func LatestMigration() int { return len(migrations) }

// UsernameLowerIndex is the expression unique index on
// LOWER(users.username): username uniqueness is case-insensitive by
// rule (every write path checks LOWER(username) under the account
// binding lock), and this index makes the database enforce it too,
// so a write path that forgets the check — or races it — cannot land
// a case-variant duplicate (Alice next to alice) that password
// sign-in then has to fail closed on.
//
// It is deliberately not a model tag and not a versioned migration:
// AutoMigrate would fail the whole start on a database that already
// holds case-duplicates, and a versioned step that skipped creation
// would be recorded as applied and never retry after an admin
// cleaned the duplicates up. Instead Open ensures it on every start
// (one catalog lookup when it already exists): duplicates present →
// warn and start without it, exactly as before this index existed;
// duplicates cleaned → the next start creates it.
const UsernameLowerIndex = "idx_users_username_lower"

// EnsureUsernameLowerIndex creates UsernameLowerIndex when it is
// missing and no case-duplicate usernames block it. It returns the
// lower-cased duplicate names when they block creation. Any failure
// is returned for the caller to log — never fatal: a read-only
// standby replica, for one, must keep starting (the index arrives
// by replication once the primary creates it).
func EnsureUsernameLowerIndex(db *gorm.DB) (dupes []string, err error) {
	exists, err := usernameLowerIndexExists(db)
	if err != nil || exists {
		return nil, err
	}
	if err := db.Raw("SELECT LOWER(username) FROM users GROUP BY LOWER(username) HAVING COUNT(*) > 1 ORDER BY 1 LIMIT 20").
		Scan(&dupes).Error; err != nil {
		return nil, err
	}
	if len(dupes) > 0 {
		return dupes, nil
	}
	// Both dialects accept this spelling. Two instances racing a
	// cold start can still collide despite IF NOT EXISTS on
	// PostgreSQL; the loser logs and the next start finds it there.
	if err := db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS " + UsernameLowerIndex + " ON users (LOWER(username))").Error; err != nil {
		return nil, err
	}
	return nil, nil
}

func usernameLowerIndexExists(db *gorm.DB) (bool, error) {
	var n int64
	var err error
	if db.Dialector.Name() == "postgres" {
		err = db.Raw("SELECT COUNT(*) FROM pg_indexes WHERE tablename = 'users' AND indexname = ?", UsernameLowerIndex).Scan(&n).Error
	} else {
		err = db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'users' AND name = ?", UsernameLowerIndex).Scan(&n).Error
	}
	return n > 0, err
}

// DropUsernameLowerIndex removes the index inside tx. Backup restore
// uses it: an archive may legitimately hold case-duplicate usernames
// from before the index existed, and restoring it must not fail on
// the destination's index; the caller re-ensures after the restore,
// which warns and stays index-less until the duplicates are cleaned.
func DropUsernameLowerIndex(tx *gorm.DB) error {
	return tx.Exec("DROP INDEX IF EXISTS " + UsernameLowerIndex).Error
}

// ensureUsernameLowerIndex is Open's best-effort wrapper: warn, never
// fail the start.
func ensureUsernameLowerIndex(db *gorm.DB) {
	dupes, err := EnsureUsernameLowerIndex(db)
	switch {
	case err != nil:
		slog.Warn("username lower index not ensured; case-insensitive uniqueness stays application-enforced", "err", err)
	case len(dupes) > 0:
		slog.Warn("case-duplicate usernames block the LOWER(username) unique index; rename the duplicates and restart to create it",
			"usernames", strings.Join(dupes, ", "))
	}
}
