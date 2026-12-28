package send

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"filefindagent/internal/send/ilink"
	"golang.org/x/sys/windows"
	_ "modernc.org/sqlite"
)

// MaxAllowedMiB prevents overflow when converting to bytes.
const MaxAllowedMiB int64 = math.MaxInt64 >> 20

type store struct {
	db    *sql.DB
	close func() error
}

type loginState struct {
	Binding ilink.Binding
	Session string
}

type job struct {
	Msg        ilink.Message
	ReceivedAt time.Time
	Ahead      int
	Noticed    bool
	Phase      string
}

// Embedding preserves the JSON field names in pre-upgrade encrypted payloads.
type queuedMessage struct {
	ilink.Message
	ReceivedAt time.Time
}

// A completed row retains only its deduplication key and completion time.
// The partial indexes avoid scanning that history on every poll.
const schema = `
CREATE TABLE IF NOT EXISTS settings (
	id INTEGER PRIMARY KEY CHECK(id = 1),
	login BLOB,
	cursor BLOB,
	max_mib INTEGER NOT NULL DEFAULT 100 CHECK(max_mib > 0)
);
INSERT OR IGNORE INTO settings(id) VALUES(1);
CREATE TABLE IF NOT EXISTS messages (
	seq INTEGER PRIMARY KEY,
	key BLOB NOT NULL UNIQUE,
	payload BLOB,
	ahead INTEGER,
	noticed INTEGER DEFAULT 0,
	phase TEXT DEFAULT '',
	done INTEGER,
	CHECK ((payload IS NULL) = (done IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS pending ON messages(seq) WHERE done IS NULL;
CREATE INDEX IF NOT EXISTS completed ON messages(done) WHERE done IS NOT NULL;
`

func openStore(dir string) (*store, error) {
	if dir == "" || strings.Contains(dir, "?") {
		return nil, errors.New("无效的微信数据目录")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := makeStoreDir(dir); err != nil {
		return nil, err
	}
	// Exclusive sharing lasts for the process lifetime even after a crash
	// leaves a stale file on disk. Multiple writers could double-submit a job.
	p, err := windows.UTF16PtrFromString(filepath.Join(dir, "send.lock"))
	if err != nil {
		return nil, err
	}
	lock, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS,
		windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "send.db")+
		"?_pragma=secure_delete(ON)&_pragma=synchronous(FULL)&_pragma=journal_mode(DELETE)")
	if err != nil {
		windows.CloseHandle(lock)
		return nil, err
	}
	s := &store{db: db, close: sync.OnceValue(func() error {
		return errors.Join(db.Close(), windows.CloseHandle(lock))
	})}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		s.close()
		return nil, err
	}
	// An interrupted lookup from a previous process cannot accept refinements.
	if _, err := db.Exec("UPDATE messages SET phase=? WHERE phase=? AND done IS NULL", sealed, working); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *store) load() (ilink.Binding, string, string, int64, error) {
	var login, token []byte
	var maxMiB int64
	var state loginState
	var cursor string
	err := s.db.QueryRow("SELECT login,cursor,max_mib FROM settings WHERE id=1").Scan(&login, &token, &maxMiB)
	if err == nil && login != nil {
		err = unprotectJSON([]byte("login"), login, &state)
		if err == nil && (!state.Binding.Valid() || state.Session == "") {
			err = errors.New("无效的微信绑定")
		}
	}
	if err == nil && token != nil {
		err = unprotectJSON([]byte("cursor"), token, &cursor)
	}
	if err == nil && (maxMiB < 1 || maxMiB > MaxAllowedMiB) {
		err = errors.New("无效的文件大小上限")
	}
	if err != nil {
		return ilink.Binding{}, "", "", 0, err
	}
	return state.Binding, state.Session, cursor, maxMiB, nil
}

func (s *store) bind(b ilink.Binding, session string) error {
	var login []byte
	var err error
	if b != (ilink.Binding{}) || session != "" {
		if !b.Valid() || session == "" {
			return errors.New("无效的微信绑定")
		}
		login, err = protectJSON([]byte("login"), loginState{b, session})
		if err != nil {
			return err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE settings SET login=?, cursor=NULL WHERE id=1", login); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM messages"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *store) setMax(n int64) error {
	if n < 1 || n > MaxAllowedMiB {
		return errors.New("无效的文件大小上限")
	}
	_, err := s.db.Exec("UPDATE settings SET max_mib=? WHERE id=1", n)
	return err
}

// Commit each poll's messages and cursor together. A crash cannot advance
// the cursor past an unrecorded request. A replay cannot create another job.
func (s *store) enqueue(msgs []ilink.Message, cursor string) (int, error) {
	receivedAt := time.Now()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM messages WHERE done <= ?", time.Now().Add(-7*24*time.Hour).Unix()); err != nil {
		return 0, err
	}
	var ahead, added int
	if len(msgs) > 0 {
		if err = tx.QueryRow("SELECT count(*) FROM messages WHERE done IS NULL AND phase<>?", merged).Scan(&ahead); err != nil {
			return 0, err
		}
	}
	for _, m := range msgs {
		if m.ID == "" || m.Context == "" || m.Text == "" {
			return 0, errors.New("缺少微信消息字段")
		}
		key := sha256.Sum256([]byte(m.ID))
		payload, err := protectJSON(key[:], queuedMessage{m, receivedAt})
		if err != nil {
			return 0, err
		}
		res, err := tx.Exec(`INSERT INTO messages(key,payload,ahead) VALUES(?,?,?)
			ON CONFLICT(key) DO NOTHING`, key[:], payload, ahead+added)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		added += int(n)
	}
	if cursor != "" {
		token, err := protectJSON([]byte("cursor"), cursor)
		if err != nil {
			return 0, err
		}
		if _, err = tx.Exec("UPDATE settings SET cursor=? WHERE id=1", token); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return added, nil
}

func (s *store) head() (*job, error)       { return s.first(false, 0) }
func (s *store) following() (*job, error)  { return s.first(false, 1) }
func (s *store) nextNotice() (*job, error) { return s.first(true, 0) }

func (s *store) first(unnoticed bool, offset int) (*job, error) {
	var j job
	var key, payload []byte
	err := s.db.QueryRow(`SELECT key,payload,ahead,noticed,phase FROM messages
		WHERE done IS NULL AND (CASE WHEN ? THEN noticed=0 ELSE phase<>? END) ORDER BY seq LIMIT 1 OFFSET ?`, unnoticed, merged, offset).
		Scan(&key, &payload, &j.Ahead, &j.Noticed, &j.Phase)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(key) != sha256.Size {
		return nil, errors.New("无效的微信消息标识")
	}
	var msg queuedMessage
	if err := unprotectJSON(key, payload, &msg); err != nil {
		return nil, err
	}
	j.Msg, j.ReceivedAt = msg.Message, msg.ReceivedAt
	return &j, nil
}

func (s *store) noticed(id string) error {
	// A refinement may be consumed while the notice is in flight.
	return s.update(id, "UPDATE messages SET noticed=CASE WHEN done IS NULL THEN 1 END WHERE key=?")
}

func (s *store) phase(id, phase string) error {
	return s.update(id, "UPDATE messages SET phase=? WHERE key=? AND done IS NULL", phase)
}

// The serial processor has already checked following(). If a poll committed
// another message since that read, classify it before starting delivery.
func (s *store) sealIfAlone(id string) (bool, error) {
	key := sha256.Sum256([]byte(id))
	res, err := s.db.Exec(`UPDATE messages SET phase=?
		WHERE key=? AND done IS NULL AND phase=? AND NOT EXISTS (
			SELECT 1 FROM messages WHERE done IS NULL AND phase<>? AND key<>?
		)`, sealed, key[:], working, merged, key[:])
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *store) finish(id string) error {
	return s.update(id, `UPDATE messages SET done=?, payload=NULL, ahead=NULL,
		noticed=NULL, phase=NULL WHERE key=? AND done IS NULL`, time.Now().Unix())
}

func (s *store) update(id, query string, args ...any) error {
	key := sha256.Sum256([]byte(id))
	res, err := s.db.Exec(query, append(args, key[:])...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

func (s *store) count() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT count(*) FROM messages WHERE done IS NULL AND phase<>?", merged).Scan(&n)
	return n, err
}
