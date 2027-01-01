// Synthetic client. Only the offline KVM fixture publishes a guest port.
// The client never creates or initializes either database.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"
)

const address = "127.0.0.1:9090"

func main() {
	if len(os.Args) == 3 {
		probe(os.Args[1], os.Args[2])
		return
	}
	pg, err := sql.Open("pgx", "sslmode=disable connect_timeout=2")
	if err != nil {
		os.Exit(1)
	}
	local := pg
	login, increment, readCount := "SELECT id FROM accounts WHERE name=$1 AND pass=$2", "UPDATE accounts SET writes=writes+1 WHERE id=$1", "SELECT writes FROM accounts WHERE id=$1"
	if os.Getenv("ACCOUNT_STORE") != "postgres" {
		local, err = sql.Open("sqlite3", "file:/data/app.sqlite?mode=rw")
		if err != nil {
			os.Exit(1)
		}
		login, increment, readCount = "SELECT id FROM accounts WHERE name=? AND pass=?", "UPDATE accounts SET writes=writes+1 WHERE id=?", "SELECT writes FROM accounts WHERE id=?"
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		user, pass, ok := r.BasicAuth()
		var id int
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err := local.QueryRowContext(ctx, login, user, pass).Scan(&id); err != nil {
			if err == sql.ErrNoRows {
				w.WriteHeader(http.StatusUnauthorized)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			statement := "INSERT INTO notes(body) VALUES ($1) RETURNING id"
			if r.Method == http.MethodPut {
				statement = "UPDATE notes SET body=$1 WHERE id=(SELECT max(id) FROM notes) RETURNING id"
			}
			var row int
			if err := pg.QueryRowContext(ctx, statement, r.URL.Query().Get("note")).Scan(&row); err != nil || row < 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if _, err := local.ExecContext(ctx, increment, id); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		var notes, role, db string
		var writes int
		if pg.QueryRowContext(ctx, "SELECT current_user,current_database(),string_agg(body, ',' ORDER BY id) FROM notes").Scan(&role, &db, &notes) != nil || local.QueryRowContext(ctx, readCount, id).Scan(&writes) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, "%s/%s %d %s", role, db, writes, notes)
	})
	listen := address
	if os.Getenv("XR_GUEST_HTTP") == "1" {
		listen = "0.0.0.0:9090"
	}
	server := &http.Server{Addr: listen, Handler: handler, ReadHeaderTimeout: 3 * time.Second}
	if server.ListenAndServe() != nil {
		os.Exit(1)
	}
}

func probe(method, note string) {
	client := http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for {
		req, err := http.NewRequest(method, "http://"+address+"/?note="+note, nil)
		if err != nil {
			os.Exit(1)
		}
		pass := "fixture"
		if note == "denied" {
			pass = "incorrect"
		}
		req.SetBasicAuth("author", pass)
		resp, err := client.Do(req)
		if err == nil {
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			if readErr != nil {
				os.Exit(1)
			}
			if resp.StatusCode != http.StatusServiceUnavailable || method != http.MethodGet {
				fmt.Printf("%d %s", resp.StatusCode, data)
				return
			}
		}
		if method != http.MethodGet || time.Now().After(deadline) {
			os.Exit(1)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
