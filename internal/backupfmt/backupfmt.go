// Package backupfmt reads and writes Polaris backup archives: a logical
// export of every table, optionally encrypted with a passphrase, that
// restores into SQLite or PostgreSQL alike.
package backupfmt

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	"github.com/cuijianzhuang/polaris/internal/secret"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// Backup format 2: a logical export. Every table is written as rows of
// plain column values (gob), so an archive restores into SQLite or
// PostgreSQL alike, whichever the panel was using when it was made.
//
//	manifest.json      format, panel version, row counts
//	tables/<t>.gob     the rows, in batches
//	ca.crt, ca.key     the internal CA (ca.key sealed with the secret key)
//	secret.key         the panel's secret key, only in encrypted archives
//
// An archive can be encrypted with a passphrase (scrypt + AES-GCM, in
// chunks). Encrypted archives carry the secret key, so they restore on a new
// server with a different key: every sealed value is re-sealed with the new
// one. Format 1 archives (a SQLite file) are converted on restore.

const (
	// MaxArchiveBytes bounds an archive read into memory.
	MaxArchiveBytes = 512 << 20
	Format          = 2
	encMagic        = "PLRSENC1"
	encChunk        = 64 << 10
	exportBatch     = 1000
)

var (
	ErrNeedPassphrase = errors.New("这是加密备份，请输入备份口令")
	ErrBadPassphrase  = errors.New("备份口令错误，或文件已损坏")
	// SealedValue matches any sealed token, v1 or v2; see secret.SealedValue.
	SealedValue = secret.SealedValue
)

func init() {
	gob.Register(time.Time{})
	gob.Register([]byte(nil))
}

type Manifest struct {
	Format  int            `json:"format"`
	Created time.Time      `json:"created"`
	Version string         `json:"version"`
	DB      string         `json:"db"`
	Tables  map[string]int `json:"tables"`
	WithKey bool           `json:"withKey"`
	// KeyVersion is the kid the archive's sealed values were written
	// with (empty for archives written before rotation support).
	KeyVersion string `json:"keyVersion,omitempty"`
}

// --- rows ---

func TableSchema(db *gorm.DB, model any) (*schema.Schema, error) {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		return nil, err
	}
	return stmt.Schema, nil
}

// columnValue turns a struct field into a plain value: JSON columns become
// their text, pointers their target (or nil), numbers int64 / float64.
func columnValue(f *schema.Field, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if vr, ok := v.(driver.Valuer); ok {
		dv, err := vr.Value()
		if err != nil {
			return nil, err
		}
		return columnValue(f, dv)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr:
		if rv.IsNil() {
			return nil, nil
		}
		return columnValue(f, rv.Elem().Interface())
	case reflect.String:
		return rv.String(), nil
	case reflect.Bool:
		return rv.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(rv.Uint()), nil
	case reflect.Float32, reflect.Float64:
		return rv.Float(), nil
	case reflect.Slice:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			if f.DataType == schema.Bytes {
				return append([]byte(nil), rv.Bytes()...), nil
			}
			return string(rv.Bytes()), nil // e.g. json.RawMessage in a text column
		}
	}
	if t, ok := v.(time.Time); ok {
		return t, nil
	}
	return nil, fmt.Errorf("%s: unsupported column type %T", f.DBName, v)
}

// ExportTable streams a table as batches of column maps.
func ExportTable(db *gorm.DB, model any, emit func([]map[string]any) error) (int, error) {
	sch, err := TableSchema(db, model)
	if err != nil {
		return 0, err
	}
	typ := reflect.TypeOf(model).Elem()
	keys := sch.PrimaryFieldDBNames
	if len(keys) == 0 { // e.g. tag_traffics: page in a stable order anyway
		for _, f := range sch.Fields {
			if f.DBName != "" {
				keys = append(keys, f.DBName)
			}
		}
	}
	order := strings.Join(keys, ", ")
	n := 0
	for off := 0; ; off += exportBatch {
		slice := reflect.New(reflect.SliceOf(typ))
		q := db.Model(model).Limit(exportBatch).Offset(off)
		if order != "" {
			q = q.Order(order)
		}
		if err := q.Find(slice.Interface()).Error; err != nil {
			return n, err
		}
		sv := slice.Elem()
		rows := make([]map[string]any, 0, sv.Len())
		for i := 0; i < sv.Len(); i++ {
			row := map[string]any{}
			for _, f := range sch.Fields {
				if f.DBName == "" {
					continue
				}
				v, _ := f.ValueOf(context.Background(), sv.Index(i))
				cv, err := columnValue(f, v)
				if err != nil {
					return n, fmt.Errorf("%s.%w", sch.Table, err)
				}
				row[f.DBName] = cv
			}
			rows = append(rows, row)
		}
		if len(rows) > 0 {
			if err := emit(rows); err != nil {
				return n, err
			}
		}
		n += len(rows)
		if sv.Len() < exportBatch {
			return n, nil
		}
	}
}

// ExportAll dumps every table: name -> gob stream of row batches.
func ExportAll(db *gorm.DB) (files map[string][]byte, counts map[string]int, err error) {
	// One snapshot covers every table and page. PostgreSQL's default READ
	// COMMITTED would still permit a different snapshot for each SELECT.
	opts := &sql.TxOptions{ReadOnly: true}
	if db.Dialector.Name() == "postgres" {
		opts.Isolation = sql.LevelRepeatableRead
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		var e error
		files, counts, e = ExportSnapshot(tx)
		return e
	}, opts)
	return
}

func ExportSnapshot(db *gorm.DB) (map[string][]byte, map[string]int, error) {
	files, counts := map[string][]byte{}, map[string]int{}
	for _, m := range store.AllModels() {
		if RuntimeControlModel(m) {
			continue
		}
		sch, err := TableSchema(db, m)
		if err != nil {
			return nil, nil, err
		}
		var buf bytes.Buffer
		enc := gob.NewEncoder(&buf)
		n, err := ExportTable(db, m, func(rows []map[string]any) error { return enc.Encode(rows) })
		if err != nil {
			return nil, nil, fmt.Errorf("导出 %s 失败: %w", sch.Table, err)
		}
		files[sch.Table], counts[sch.Table] = buf.Bytes(), n
	}
	return files, counts, nil
}

// ImportAll replaces every table's rows with the archive's, re-sealing
// secrets with reseal. Columns the current schema lacks are dropped; tables
// the archive lacks end up empty.
func ImportAll(tx *gorm.DB, tables map[string][]byte, reseal func(string) string) error {
	for _, m := range store.AllModels() {
		switch m.(type) {
		case *store.RelayBusinessStatus, *store.NodeRouteTrace, *store.NodeRouteLine, *store.NodeRouteScheduleState:
			if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(m).Error; err != nil {
				return err
			}
			continue
		}
		if RuntimeControlModel(m) {
			continue
		}
		sch, err := TableSchema(tx, m)
		if err != nil {
			return err
		}
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(m).Error; err != nil {
			return fmt.Errorf("清空 %s 失败: %w", sch.Table, err)
		}
		data, ok := tables[sch.Table]
		if !ok || len(data) == 0 {
			continue
		}
		cols := map[string]bool{}
		for _, f := range sch.Fields {
			if f.DBName != "" {
				cols[f.DBName] = true
			}
		}
		dec := gob.NewDecoder(bytes.NewReader(data))
		for {
			var rows []map[string]any
			if err := dec.Decode(&rows); err == io.EOF {
				break
			} else if err != nil {
				return fmt.Errorf("读取 %s 失败: %w", sch.Table, err)
			}
			for _, r := range rows {
				// A restored archive predates the current database schema. Startup
				// migrations have already run on the empty destination, so infer
				// legacy values from archive columns, not destination columns.
				if _, cdn := m.(*store.CDNProfile); cdn {
					if err := restoreCDNPins(r); err != nil {
						return err
					}
				}
				if _, user := m.(*store.User); user {
					restoreUserEmailVerified(r)
				}
				for k, v := range r {
					switch x := v.(type) {
					case string:
						r[k] = reseal(x)
					case []byte:
						r[k] = []byte(reseal(string(x)))
					}
					if !cols[k] {
						delete(r, k)
					}
				}
			}
			if _, err := InsertRows(tx, m, sch, rows); err != nil {
				return err
			}
		}
		if err := ResetSequences(tx, sch); err != nil {
			return err
		}
	}
	return nil
}

// Preserve hand-entered domains from archives written before pinned_hosts.
// An explicit empty value belongs to a newer archive and must stay empty.
func restoreCDNPins(row map[string]any) error {
	if _, present := row["pinned_hosts"]; present {
		return nil
	}
	var data []byte
	switch v := row["preferred_ips"].(type) {
	case string:
		data = []byte(v)
	case []byte:
		data = v
	case nil:
	default:
		return errors.New("备份中的 CDN 优选地址格式不正确")
	}
	var hosts []string
	if len(data) > 0 {
		if err := json.Unmarshal(data, &hosts); err != nil {
			return fmt.Errorf("备份中的 CDN 优选地址格式不正确: %w", err)
		}
	}
	pinned := []string{}
	for _, host := range hosts {
		if net.ParseIP(host) == nil {
			pinned = append(pinned, host)
		}
	}
	b, err := json.Marshal(pinned)
	if err != nil {
		return err
	}
	row["pinned_hosts"] = string(b)
	return nil
}

// Archives written before email_verified existed carry addresses
// that could all locate their account; grandfather them verified,
// exactly as migration 6 does for a live database, so restoring an
// old backup does not lock e-mail sign-in out. An explicit value in
// a newer archive is kept as written.
func restoreUserEmailVerified(row map[string]any) {
	if _, present := row["email_verified"]; present {
		return
	}
	if email, _ := row["email"].(string); email != "" {
		row["email_verified"] = true
	}
}

// InsertRows writes exported rows into tx. Text longer than a column's
// size is cut to fit when the target enforces sizes (PostgreSQL; SQLite
// never did); the cut columns are returned as "table.column".
func InsertRows(tx *gorm.DB, m any, sch *schema.Schema, rows []map[string]any) ([]string, error) {
	var cut []string
	if tx.Dialector.Name() == "postgres" {
		seen := map[string]bool{}
		for _, f := range sch.Fields {
			if f.DBName == "" || f.Size <= 0 || f.DataType != schema.String {
				continue
			}
			for _, r := range rows {
				v, ok := r[f.DBName].(string)
				if !ok || utf8.RuneCountInString(v) <= f.Size {
					continue
				}
				if secret.ContainsSealed(v) {
					return nil, fmt.Errorf("%s.%s: 加密内容超过列长度 %d，无法截断", sch.Table, f.DBName, f.Size)
				}
				r[f.DBName] = string([]rune(v)[:f.Size])
				if !seen[f.DBName] {
					seen[f.DBName] = true
					cut = append(cut, sch.Table+"."+f.DBName)
				}
			}
		}
	}
	for i := 0; i < len(rows); i += 100 {
		batch := rows[i:min(i+100, len(rows))]
		// By table name: with Model(m), gorm on PostgreSQL follows a batch of
		// map rows with a second INSERT of just their ids (duplicate keys).
		if err := tx.Table(sch.Table).Create(&batch).Error; err != nil {
			return nil, fmt.Errorf("写入 %s 失败: %w", sch.Table, err)
		}
	}
	return cut, nil
}

// ResetSequences moves PostgreSQL serial sequences past the copied ids
// (explicit ids leave them behind).
func ResetSequences(tx *gorm.DB, sch *schema.Schema) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	for _, f := range sch.Fields {
		if !f.AutoIncrement || f.DBName == "" {
			continue
		}
		q := fmt.Sprintf(`SELECT setval(seq, COALESCE((SELECT MAX(%[2]s) FROM %[1]s), 0) + 1, false)
			FROM (SELECT pg_get_serial_sequence(?, ?) AS seq) s WHERE seq IS NOT NULL`,
			tx.Statement.Quote(sch.Table), tx.Statement.Quote(f.DBName))
		if err := tx.Exec(q, sch.Table, f.DBName).Error; err != nil {
			return fmt.Errorf("重置 %s 序列失败: %w", sch.Table, err)
		}
	}
	return nil
}

// Resealer re-encrypts values sealed with from so that to opens them.
func Resealer(from, to *secret.BoxSet) func(string) string {
	if from == to {
		return func(s string) string { return s }
	}
	return func(s string) string {
		if !secret.ContainsSealed(s) {
			return s
		}
		return SealedValue.ReplaceAllStringFunc(s, func(m string) string {
			if pt, err := from.Open(m); err == nil {
				return to.Seal(pt)
			}
			return m
		})
	}
}

// --- encryption ---

func backupKey(pass string, salt []byte) (cipher.AEAD, error) {
	k, err := scrypt.Key([]byte(pass), salt, 1<<15, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

type encWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	prefix [4]byte
	ctr    uint64
	buf    []byte
}

// EncryptWriter wraps w: magic, salt, nonce prefix, then sealed chunks
// (length-prefixed; the last one is marked in its additional data).
func EncryptWriter(w io.Writer, pass string) (io.WriteCloser, error) {
	salt := make([]byte, 16)
	e := &encWriter{w: w}
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(e.prefix[:]); err != nil {
		return nil, err
	}
	aead, err := backupKey(pass, salt)
	if err != nil {
		return nil, err
	}
	e.aead = aead
	if _, err := w.Write(append(append([]byte(encMagic), salt...), e.prefix[:]...)); err != nil {
		return nil, err
	}
	return e, nil
}

func (e *encWriter) nonce() []byte {
	n := make([]byte, 12)
	copy(n, e.prefix[:])
	binary.BigEndian.PutUint64(n[4:], e.ctr)
	return n
}

func (e *encWriter) chunk(p []byte, final bool) error {
	aad := []byte{0}
	if final {
		aad[0] = 1
	}
	ct := e.aead.Seal(nil, e.nonce(), p, aad)
	e.ctr++
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := e.w.Write(l[:]); err != nil {
		return err
	}
	_, err := e.w.Write(ct)
	return err
}

func (e *encWriter) Write(p []byte) (int, error) {
	e.buf = append(e.buf, p...)
	for len(e.buf) > encChunk {
		if err := e.chunk(e.buf[:encChunk], false); err != nil {
			return 0, err
		}
		e.buf = e.buf[encChunk:]
	}
	return len(p), nil
}

func (e *encWriter) Close() error { return e.chunk(e.buf, true) }

type decReader struct {
	r    io.Reader
	enc  encWriter // nonce state
	buf  []byte
	done bool
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.done {
			return 0, io.EOF
		}
		var l [4]byte
		if _, err := io.ReadFull(d.r, l[:]); err != nil {
			return 0, errors.New("备份文件不完整")
		}
		n := binary.BigEndian.Uint32(l[:])
		if n > encChunk+64 {
			return 0, ErrBadPassphrase
		}
		ct := make([]byte, n)
		if _, err := io.ReadFull(d.r, ct); err != nil {
			return 0, errors.New("备份文件不完整")
		}
		nonce := d.enc.nonce()
		pt, err := d.enc.aead.Open(nil, nonce, ct, []byte{0})
		if err != nil {
			if pt, err = d.enc.aead.Open(nil, nonce, ct, []byte{1}); err != nil {
				return 0, ErrBadPassphrase
			}
			d.done = true
		}
		d.enc.ctr++
		d.buf = pt
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}

// DecryptReader undoes EncryptWriter; r must start at the magic.
func DecryptReader(r io.Reader, pass string) (io.Reader, error) {
	head := make([]byte, len(encMagic)+16+4)
	if _, err := io.ReadFull(r, head); err != nil || string(head[:len(encMagic)]) != encMagic {
		return nil, errors.New("不是加密备份")
	}
	if pass == "" {
		return nil, ErrNeedPassphrase
	}
	aead, err := backupKey(pass, head[len(encMagic):len(encMagic)+16])
	if err != nil {
		return nil, err
	}
	d := &decReader{r: r}
	d.enc.aead = aead
	copy(d.enc.prefix[:], head[len(encMagic)+16:])
	return d, nil
}

// --- archives ---

type Archive struct {
	Manifest Manifest
	Tables   map[string][]byte
	CACert   []byte
	CAKey    []byte
	Key      string // secret key of the source panel (encrypted archives)
}

// WriteArchive writes a format-2 archive of st (and the CA in dataDir) to w,
// encrypted when pass is set.
func WriteArchive(w io.Writer, st *store.Store, dataDir, secretKey, pass, version string) error {
	tables, counts, err := ExportAll(st.DB)
	if err != nil {
		return err
	}
	out := io.Writer(w)
	var ew io.WriteCloser
	if pass != "" {
		if ew, err = EncryptWriter(w, pass); err != nil {
			return err
		}
		out = ew
	}
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	add := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)), ModTime: time.Now()}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	man, _ := json.MarshalIndent(Manifest{Format: Format, Created: time.Now(), Version: version,
		DB: st.DB.Dialector.Name(), Tables: counts, WithKey: pass != "", KeyVersion: secret.KidFor(secretKey)}, "", "  ")
	if err := add("manifest.json", man); err != nil {
		return err
	}
	for name, b := range tables {
		if err := add("tables/"+name+".gob", b); err != nil {
			return err
		}
	}
	for _, n := range []string{"ca.crt", "ca.key"} {
		if b, err := os.ReadFile(filepath.Join(dataDir, n)); err == nil {
			if err := add(n, b); err != nil {
				return err
			}
		}
	}
	if pass != "" {
		if err := add("secret.key", []byte(secretKey)); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if ew != nil {
		return ew.Close()
	}
	return nil
}

// ReadArchive reads a backup (encrypted or not, format 1 or 2) into memory.
func ReadArchive(r io.Reader, pass string, box *secret.BoxSet) (*Archive, error) {
	head := make([]byte, 16)
	n, _ := io.ReadFull(r, head)
	r = io.MultiReader(bytes.NewReader(head[:n]), io.LimitReader(r, MaxArchiveBytes))
	if n >= len(encMagic) && string(head[:len(encMagic)]) == encMagic {
		dr, err := DecryptReader(r, pass)
		if err != nil {
			return nil, err
		}
		r = dr
		head = make([]byte, 16)
		n, _ = io.ReadFull(r, head)
		r = io.MultiReader(bytes.NewReader(head[:n]), r)
	}
	files := map[string][]byte{}
	switch {
	case n >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("解压失败: %w", err)
		}
		tr := tar.NewReader(gz)
		total := 0
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("解压失败: %w", err)
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			b, err := io.ReadAll(io.LimitReader(tr, MaxArchiveBytes))
			if err != nil {
				return nil, fmt.Errorf("解压失败: %w", err)
			}
			if total += len(b); total > MaxArchiveBytes {
				return nil, errors.New("备份过大")
			}
			files[h.Name] = b
		}
	case n == 16 && string(head) == "SQLite format 3\x00":
		b, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		files["polaris.db"] = b
	default:
		return nil, errors.New("不是 Polaris 备份文件")
	}
	arc := &Archive{CACert: files["ca.crt"], CAKey: files["ca.key"], Key: string(files["secret.key"]), Tables: map[string][]byte{}}
	if (arc.CACert == nil) != (arc.CAKey == nil) {
		return nil, errors.New("备份中的 CA 证书不完整")
	}
	if db, ok := files["polaris.db"]; ok { // format 1: convert the SQLite file
		tables, counts, err := convertLegacyDB(db, box)
		if err != nil {
			return nil, err
		}
		arc.Tables, arc.Manifest = tables, Manifest{Format: 1, DB: "sqlite", Tables: counts}
		return arc, nil
	}
	man, ok := files["manifest.json"]
	if !ok {
		return nil, errors.New("备份中没有数据")
	}
	if err := json.Unmarshal(man, &arc.Manifest); err != nil {
		return nil, fmt.Errorf("备份清单损坏: %w", err)
	}
	if arc.Manifest.Format > Format {
		return nil, fmt.Errorf("备份来自更新版本的面板（格式 %d），请先升级面板", arc.Manifest.Format)
	}
	for name, b := range files {
		if t, ok := strings.CutPrefix(name, "tables/"); ok {
			arc.Tables[strings.TrimSuffix(t, ".gob")] = b
		}
	}
	return arc, nil
}

func convertLegacyDB(db []byte, box *secret.BoxSet) (map[string][]byte, map[string]int, error) {
	dir, err := os.MkdirTemp("", "polaris-restore-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "polaris.db")
	if err := os.WriteFile(path, db, 0o600); err != nil {
		return nil, nil, err
	}
	st, err := store.Open(path, box, false)
	if err != nil {
		return nil, nil, fmt.Errorf("数据库无法打开: %w", err)
	}
	defer st.Close()
	var check string
	if st.DB.Raw("PRAGMA integrity_check").Scan(&check); check != "ok" {
		return nil, nil, fmt.Errorf("数据库已损坏: %s", check)
	}
	return ExportAll(st.DB)
}

// SourceBoxSet is the box set that opens the archive's sealed values:
// the panel's own keys, plus the archive's embedded key when it carries
// one (encrypted backups), plus an explicitly supplied previous key
// (restoring an old backup after a rotation). The archive's recorded key
// version, when present, must be one the set knows; the CA key must open.
func (arc *Archive) SourceBoxSet(box *secret.BoxSet, extraPrevious string) (*secret.BoxSet, error) {
	src := box.WithKey(extraPrevious)
	if arc.Key != "" {
		src = src.WithKey(arc.Key)
	}
	if arc.Manifest.KeyVersion != "" && !src.KnowsKid(arc.Manifest.KeyVersion) {
		return nil, fmt.Errorf("备份使用密钥版本 %s（secret_key），当前面板不知道这个密钥；恢复时提供旧密钥（polaris restore --previous-secret-key …，或设 POLARIS_SECRET_KEY_PREVIOUS）", arc.Manifest.KeyVersion)
	}
	if arc.CAKey != nil {
		if _, err := src.Open(strings.TrimSpace(string(arc.CAKey))); err != nil {
			return nil, errors.New("无法解密备份：它来自使用不同 secret_key 的面板。请在原面板设置备份口令后重新备份（加密备份会附带密钥，可恢复到任何服务器），或恢复时提供旧密钥（polaris restore --previous-secret-key …）")
		}
	}
	return src, nil
}

// Validate checks an archive can be restored into this panel.
// extraPrevious is an old key supplied explicitly for a pre-rotation
// backup (the panel's configured previous key is already in box).
func (arc *Archive) Validate(box *secret.BoxSet, extraPrevious string) error {
	if _, err := arc.SourceBoxSet(box, extraPrevious); err != nil {
		return err
	}
	if len(arc.Tables["admins"]) == 0 {
		return errors.New("备份中没有管理员账号")
	}
	return nil
}

func RuntimeControlModel(m any) bool {
	switch m.(type) {
	case *store.PortalSession, *store.PortalSessionEpoch:
		return true
	case *store.RestoreDrill, *store.ClusterOperation, *store.ClusterDelivery, *store.ClusterMember, *store.OperationalStatus, *store.NotificationState, *store.RelayBusinessStatus, *store.NodeRouteTrace, *store.NodeRouteLine, *store.NodeRouteScheduleState, *store.UpgradeRollout:
		return true
	}
	return false
}
