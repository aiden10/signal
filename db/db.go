package db

import (
	"database/sql"
	"encoding/binary"
	"log"
	"math"
	"strings"
	"time"

	"signal/models"

	_ "modernc.org/sqlite"
)

type Database struct {
    conn *sql.DB
}

type Memory struct {
    ID      int
	Author string
    Content string
    Vector  []float32
	CreatedAt time.Time
}

type AgentLogEntry struct {
    ID        int
    GroupID   string
    Sender    string
    Prompt    string
    Trace     string
    CreatedAt time.Time
}

func NewDatabase(path string) (*Database, error) {
    conn, err := sql.Open("sqlite", path)
    if err != nil {
        return nil, err
    }
    conn.SetMaxOpenConns(1)
    if err := conn.Ping(); err != nil {
        return nil, err
    }
    if _, err := conn.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`); err != nil {
        log.Printf("Warning: failed to configure sqlite pragmas: %v", err)
    }
    return &Database{conn: conn}, nil
}

func (db *Database) Migrate() error {
    _, err := db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS memory (
            id INTEGER PRIMARY KEY,
            group_id TEXT,
			author TEXT,
            content TEXT,
            vector BLOB,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS settings (
            group_id TEXT NOT NULL,
            setting_key TEXT NOT NULL,
            value TEXT NOT NULL,
            PRIMARY KEY (group_id, setting_key)
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS bot_messages (
            group_id TEXT NOT NULL,
            timestamp INTEGER NOT NULL,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            PRIMARY KEY (group_id, timestamp)
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS message_attachments (
            group_id TEXT NOT NULL,
            message_timestamp INTEGER NOT NULL,
            attachment_id TEXT NOT NULL,
            content_type TEXT NOT NULL DEFAULT '',
            filename TEXT NOT NULL DEFAULT '',
            size INTEGER NOT NULL DEFAULT 0,
            PRIMARY KEY (group_id, message_timestamp, attachment_id)
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS allowed_users (
            phone TEXT PRIMARY KEY,
            added_by TEXT NOT NULL DEFAULT '',
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS agent_logs (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            group_id TEXT NOT NULL,
            sender TEXT NOT NULL DEFAULT '',
            prompt TEXT NOT NULL DEFAULT '',
            trace TEXT NOT NULL DEFAULT '',
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS group_memory (
            group_id TEXT PRIMARY KEY,
            content TEXT NOT NULL DEFAULT '',
            updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`
        CREATE TABLE IF NOT EXISTS api_usage (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            year_month TEXT NOT NULL,
            model TEXT NOT NULL,
            input_tokens INTEGER NOT NULL DEFAULT 0,
            cached_tokens INTEGER NOT NULL DEFAULT 0,
            output_tokens INTEGER NOT NULL DEFAULT 0,
            thoughts_tokens INTEGER NOT NULL DEFAULT 0,
            cost_usd REAL NOT NULL DEFAULT 0,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP
        )
    `)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`CREATE INDEX IF NOT EXISTS idx_memory_group_id ON memory (group_id, id)`)
    if err != nil {
        return err
    }

    _, err = db.conn.Exec(`CREATE INDEX IF NOT EXISTS idx_api_usage_month ON api_usage (year_month)`)
    return err
}

func (db *Database) Close() error {
    return db.conn.Close()
}

func (db *Database) InsertMemory(groupId, author, content string, vector []float32) error {
    var blob []byte
    if len(vector) > 0 {
        blob = float32SliceToBytes(vector)
    }
    _, err := db.conn.Exec(
        "INSERT INTO memory (group_id, author, content, vector, created_at) VALUES (?, ?, ?, ?, ?)",
        groupId, author, content, blob, time.Now().UTC(),
    )
    if err != nil {
        log.Printf("Error creating record: %v", err)
    }
    return err
}

func (db *Database) InsertMessage(groupId, author, content string) error {
    return db.InsertMemory(groupId, author, content, nil)
}

func float32SliceToBytes(v []float32) []byte {
    buf := make([]byte, len(v)*4)
    for i, f := range v {
        binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
    }
    return buf
}

func bytesToFloat32Slice(b []byte) []float32 {
    v := make([]float32, len(b)/4)
    for i := range v {
        v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
    }
    return v
}

func (db *Database) GetAllMemories(groupId string) ([]Memory, error) {
    rows, err := db.conn.Query(
        "SELECT id, author, content, vector, created_at FROM memory WHERE group_id = ?", groupId,
    )
    if err != nil {
        return nil, err
    }
    defer rows.Close()

    var memories []Memory
    for rows.Next() {
        var m Memory
        var blob []byte
        if err := rows.Scan(&m.ID, &m.Author, &m.Content, &blob, &m.CreatedAt); err != nil {
            return nil, err
        }
        m.Vector = bytesToFloat32Slice(blob)
        memories = append(memories, m)
    }
    return memories, nil
}

func (db *Database) GetSettings(groupId string) (map[string]string, error) {
    rows, err := db.conn.Query(
        "SELECT setting_key, value FROM settings WHERE group_id = ?", groupId,
    )
    if err != nil {
        return nil, err
    }
    defer rows.Close()

    settings := make(map[string]string)
    for rows.Next() {
        var key, value string
        if err := rows.Scan(&key, &value); err != nil {
            return nil, err
        }
        settings[key] = value
    }
    return settings, rows.Err()
}

func (db *Database) SetSetting(groupId, key, value string) error {
    _, err := db.conn.Exec(`
        INSERT INTO settings (group_id, setting_key, value) VALUES (?, ?, ?)
        ON CONFLICT(group_id, setting_key) DO UPDATE SET value = excluded.value
    `, groupId, key, value)
    if err != nil {
        log.Printf("Error saving setting: %v", err)
    }
    return err
}

func (db *Database) DeleteSettings(groupId string) error {
    _, err := db.conn.Exec("DELETE FROM settings WHERE group_id = ?", groupId)
    if err != nil {
        log.Printf("Error deleting settings: %v", err)
    }
    return err
}

func (db *Database) InsertBotMessage(groupId string, timestamp int64) error {
    _, err := db.conn.Exec(
        "INSERT OR REPLACE INTO bot_messages (group_id, timestamp) VALUES (?, ?)",
        groupId, timestamp,
    )
    if err != nil {
        log.Printf("Error saving bot message: %v", err)
    }
    return err
}

func (db *Database) IsBotMessage(groupId string, timestamp int64) (bool, error) {
    var count int
    err := db.conn.QueryRow(
        "SELECT COUNT(*) FROM bot_messages WHERE group_id = ? AND timestamp = ?",
        groupId, timestamp,
    ).Scan(&count)
    if err != nil {
        log.Printf("Error checking bot message: %v", err)
        return false, err
    }
    return count > 0, nil
}

func (db *Database) InsertMessageAttachments(groupId string, timestamp int64, attachments []models.Attachment) error {
    for _, attachment := range attachments {
        if attachment.ID == "" {
            continue
        }

        _, err := db.conn.Exec(`
            INSERT OR REPLACE INTO message_attachments
                (group_id, message_timestamp, attachment_id, content_type, filename, size)
            VALUES (?, ?, ?, ?, ?, ?)
        `, groupId, timestamp, attachment.ID, attachment.ContentType, attachment.Filename, attachment.Size)
        if err != nil {
            log.Printf("Error saving message attachment: %v", err)
            return err
        }
    }
    return nil
}

func (db *Database) GetMessageAttachments(groupId string, timestamp int64) ([]models.Attachment, error) {
    rows, err := db.conn.Query(`
        SELECT attachment_id, content_type, filename, size
        FROM message_attachments
        WHERE group_id = ? AND message_timestamp = ?
    `, groupId, timestamp)
    if err != nil {
        log.Printf("Error getting message attachments: %v", err)
        return nil, err
    }
    defer rows.Close()

    var attachments []models.Attachment
    for rows.Next() {
        var attachment models.Attachment
        if err := rows.Scan(&attachment.ID, &attachment.ContentType, &attachment.Filename, &attachment.Size); err != nil {
            log.Printf("Error getting message attachments: %v", err)
            return nil, err
        }
        attachments = append(attachments, attachment)
    }
    return attachments, rows.Err()
}

func (db *Database) GetRecentMessages(groupId string, n int) []models.Message {
    rows, err := db.conn.Query(
        "SELECT author, content FROM memory WHERE group_id = ? ORDER BY id DESC LIMIT ?",
        groupId, n,
    )
    if err != nil {
        log.Printf("Error recent messages: %v", err)
		return []models.Message{}
    }
    defer rows.Close()

    var messages []models.Message
    for rows.Next() {
        var m models.Message
        if err := rows.Scan(&m.Author, &m.Text); err != nil {
            log.Printf("Error recent messages: %v", err)
			return []models.Message{}
        }
        
        messages = append([]models.Message{m}, messages...)
    }
    return messages
}

func (db *Database) SearchMessages(groupId, query, author string, limit int) ([]models.StoredMessage, error) {
    if limit <= 0 {
        limit = 20
    }
    if limit > 50 {
        limit = 50
    }

    var clauses []string
    var args []any
    clauses = append(clauses, "group_id = ?")
    args = append(args, groupId)

    for _, term := range strings.Fields(strings.ToLower(strings.TrimSpace(query))) {
        clauses = append(clauses, "LOWER(content) LIKE ?")
        args = append(args, "%"+term+"%")
    }

    if author = strings.TrimSpace(author); author != "" {
        clauses = append(clauses, "LOWER(author) LIKE ?")
        args = append(args, "%"+strings.ToLower(author)+"%")
    }

    args = append(args, limit)
    sqlQuery := "SELECT id, author, content, created_at FROM memory WHERE " +
        strings.Join(clauses, " AND ") +
        " ORDER BY id DESC LIMIT ?"

    rows, err := db.conn.Query(sqlQuery, args...)
    if err != nil {
        return nil, err
    }
    defer rows.Close()

    var results []models.StoredMessage
    for rows.Next() {
        var m models.StoredMessage
        var created time.Time
        if err := rows.Scan(&m.ID, &m.Author, &m.Text, &created); err != nil {
            return nil, err
        }
        m.CreatedAt = created.UTC().Format("2006-01-02 15:04 UTC")
        results = append([]models.StoredMessage{m}, results...)
    }
    return results, rows.Err()
}

func (db *Database) GetMessagesAround(groupId string, centerID, before, after int) ([]models.StoredMessage, error) {
    if before < 0 {
        before = 0
    }
    if before > 25 {
        before = 25
    }
    if after < 0 {
        after = 0
    }
    if after > 25 {
        after = 25
    }

    var results []models.StoredMessage

    if before > 0 {
        rows, err := db.conn.Query(`
            SELECT id, author, content, created_at
            FROM memory
            WHERE group_id = ? AND id < ?
            ORDER BY id DESC
            LIMIT ?
        `, groupId, centerID, before)
        if err != nil {
            return nil, err
        }
        var prev []models.StoredMessage
        for rows.Next() {
            var m models.StoredMessage
            var created time.Time
            if err := rows.Scan(&m.ID, &m.Author, &m.Text, &created); err != nil {
                rows.Close()
                return nil, err
            }
            m.CreatedAt = created.UTC().Format("2006-01-02 15:04 UTC")
            prev = append([]models.StoredMessage{m}, prev...)
        }
        if err := rows.Err(); err != nil {
            rows.Close()
            return nil, err
        }
        rows.Close()
        results = append(results, prev...)
    }

    rows, err := db.conn.Query(`
        SELECT id, author, content, created_at
        FROM memory
        WHERE group_id = ? AND id >= ?
        ORDER BY id ASC
        LIMIT ?
    `, groupId, centerID, after+1)
    if err != nil {
        return nil, err
    }
    defer rows.Close()

    for rows.Next() {
        var m models.StoredMessage
        var created time.Time
        if err := rows.Scan(&m.ID, &m.Author, &m.Text, &created); err != nil {
            return nil, err
        }
        m.CreatedAt = created.UTC().Format("2006-01-02 15:04 UTC")
        results = append(results, m)
    }
    return results, rows.Err()
}

func (db *Database) GetGroupMemory(groupId string) (string, error) {
    var content string
    err := db.conn.QueryRow(
        "SELECT content FROM group_memory WHERE group_id = ?",
        groupId,
    ).Scan(&content)
    if err == sql.ErrNoRows {
        return "", nil
    }
    if err != nil {
        return "", err
    }
    return content, nil
}

func (db *Database) SetGroupMemory(groupId, content string) error {
    _, err := db.conn.Exec(`
        INSERT INTO group_memory (group_id, content, updated_at) VALUES (?, ?, ?)
        ON CONFLICT(group_id) DO UPDATE SET content = excluded.content, updated_at = excluded.updated_at
    `, groupId, content, time.Now().UTC())
    if err != nil {
        log.Printf("Error saving group memory: %v", err)
    }
    return err
}

func (db *Database) AppendGroupMemory(groupId, addition string) (string, error) {
    addition = strings.TrimSpace(addition)
    if addition == "" {
        return db.GetGroupMemory(groupId)
    }

    existing, err := db.GetGroupMemory(groupId)
    if err != nil {
        return "", err
    }

    var updated string
    if strings.TrimSpace(existing) == "" {
        updated = addition
    } else {
        updated = strings.TrimRight(existing, "\n") + "\n" + addition
    }

    if err := db.SetGroupMemory(groupId, updated); err != nil {
        return "", err
    }
    return updated, nil
}

func (db *Database) InsertAPIUsage(entry models.APIUsage) error {
    yearMonth := strings.TrimSpace(entry.YearMonth)
    if yearMonth == "" {
        yearMonth = time.Now().UTC().Format("2006-01")
    }
    _, err := db.conn.Exec(`
        INSERT INTO api_usage
            (year_month, model, input_tokens, cached_tokens, output_tokens, thoughts_tokens, cost_usd, created_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
    `, yearMonth, entry.Model, entry.InputTokens, entry.CachedTokens, entry.OutputTokens, entry.ThoughtsTokens, entry.CostUSD, time.Now().UTC())
    if err != nil {
        log.Printf("Error recording API usage: %v", err)
    }
    return err
}

func (db *Database) GetMonthlyAPIUsage(yearMonth string) (models.MonthlyUsageSummary, error) {
    if strings.TrimSpace(yearMonth) == "" {
        yearMonth = time.Now().UTC().Format("2006-01")
    }
    summary := models.MonthlyUsageSummary{YearMonth: yearMonth}

    err := db.conn.QueryRow(`
        SELECT
            COUNT(*),
            COALESCE(SUM(input_tokens), 0),
            COALESCE(SUM(cached_tokens), 0),
            COALESCE(SUM(output_tokens), 0),
            COALESCE(SUM(thoughts_tokens), 0),
            COALESCE(SUM(cost_usd), 0)
        FROM api_usage
        WHERE year_month = ?
    `, yearMonth).Scan(
        &summary.CallCount,
        &summary.InputTokens,
        &summary.CachedTokens,
        &summary.OutputTokens,
        &summary.ThoughtsTokens,
        &summary.CostUSD,
    )
    if err != nil {
        return summary, err
    }

    rows, err := db.conn.Query(
        "SELECT DISTINCT model FROM api_usage WHERE year_month = ? ORDER BY model ASC",
        yearMonth,
    )
    if err != nil {
        return summary, err
    }
    defer rows.Close()

    for rows.Next() {
        var model string
        if err := rows.Scan(&model); err != nil {
            return summary, err
        }
        summary.Models = append(summary.Models, model)
    }
    return summary, rows.Err()
}

func (db *Database) AddAllowedUser(phone, addedBy string) error {
    _, err := db.conn.Exec(`
        INSERT INTO allowed_users (phone, added_by) VALUES (?, ?)
        ON CONFLICT(phone) DO UPDATE SET added_by = excluded.added_by
    `, phone, addedBy)
    if err != nil {
        log.Printf("Error adding allowed user: %v", err)
    }
    return err
}

func (db *Database) RemoveAllowedUser(phone string) (bool, error) {
    res, err := db.conn.Exec("DELETE FROM allowed_users WHERE phone = ?", phone)
    if err != nil {
        log.Printf("Error removing allowed user: %v", err)
        return false, err
    }
    rows, err := res.RowsAffected()
    if err != nil {
        return false, err
    }
    return rows > 0, nil
}

func (db *Database) IsAllowedUser(phone string) (bool, error) {
    var count int
    err := db.conn.QueryRow(
        "SELECT COUNT(*) FROM allowed_users WHERE phone = ?",
        phone,
    ).Scan(&count)
    if err != nil {
        log.Printf("Error checking allowed user: %v", err)
        return false, err
    }
    return count > 0, nil
}

func (db *Database) ListAllowedUsers() ([]string, error) {
    rows, err := db.conn.Query("SELECT phone FROM allowed_users ORDER BY phone ASC")
    if err != nil {
        log.Printf("Error listing allowed users: %v", err)
        return nil, err
    }
    defer rows.Close()

    var phones []string
    for rows.Next() {
        var phone string
        if err := rows.Scan(&phone); err != nil {
            return nil, err
        }
        phones = append(phones, phone)
    }
    return phones, rows.Err()
}

func (db *Database) InsertAgentLog(groupId, sender, prompt, trace string) error {
    _, err := db.conn.Exec(
        "INSERT INTO agent_logs (group_id, sender, prompt, trace, created_at) VALUES (?, ?, ?, ?, ?)",
        groupId, sender, prompt, trace, time.Now().UTC(),
    )
    if err != nil {
        log.Printf("Error inserting agent log: %v", err)
        return err
    }

    // Keep the most recent 100 agent runs per group so the DB stays bounded.
    _, _ = db.conn.Exec(`
        DELETE FROM agent_logs
        WHERE group_id = ?
          AND id NOT IN (
              SELECT id FROM agent_logs WHERE group_id = ? ORDER BY id DESC LIMIT 100
          )
    `, groupId, groupId)
    return nil
}

func (db *Database) GetRecentAgentLogs(groupId string, limit int) ([]AgentLogEntry, error) {
    if limit <= 0 {
        limit = 1
    }
    rows, err := db.conn.Query(`
        SELECT id, group_id, sender, prompt, trace, created_at
        FROM agent_logs
        WHERE group_id = ?
        ORDER BY id DESC
        LIMIT ?
    `, groupId, limit)
    if err != nil {
        log.Printf("Error getting agent logs: %v", err)
        return nil, err
    }
    defer rows.Close()

    var entries []AgentLogEntry
    for rows.Next() {
        var entry AgentLogEntry
        if err := rows.Scan(&entry.ID, &entry.GroupID, &entry.Sender, &entry.Prompt, &entry.Trace, &entry.CreatedAt); err != nil {
            return nil, err
        }
        entries = append(entries, entry)
    }
    return entries, rows.Err()
}
