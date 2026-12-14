// Read-only queries on the bridge's SQLite files, which the bridge keeps writing to.
package main

import (
	"database/sql"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// queryAll opens the file for one query, as the bridge may create it after this server starts.
func queryAll[T any](path, query string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func messagesQuery[T any](query string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	return queryAll(messagesDBPath, query, scan, args...)
}

// sessionQuery reads the whatsmeow session database. It only adds names, so when the file is missing
// or its schema changed it returns nothing and the JIDs are shown instead.
func sessionQuery[T any](query string, scan func(*sql.Rows) (T, error), args ...any) []T {
	result, err := queryAll(sessionDBPath, query, scan, args...)
	if err != nil {
		return nil
	}
	return result
}

func scanString(rows *sql.Rows) (string, error) {
	var s string
	return s, rows.Scan(&s)
}

func scanNullString(rows *sql.Rows) (*string, error) {
	var s sql.NullString
	err := rows.Scan(&s)
	if !s.Valid {
		return nil, err
	}
	return &s.String, err
}

// storedTime is the text form the bridge stores times in (local time with offset); SQL compares times as text.
func storedTime(moment time.Time) string {
	return moment.Local().Format("2006-01-02 15:04:05-07:00")
}
