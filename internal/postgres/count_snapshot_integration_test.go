//go:build integration

package postgres_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-rest/internal/tables"
)

// gatedFixture is a view of todos whose reads wait at a gate: an advisory lock that the test
// holds while another connection writes. The read's snapshot is taken before it waits.
const gatedFixture = `
CREATE FUNCTION integration.pass_gate() RETURNS boolean LANGUAGE plpgsql VOLATILE AS $$
BEGIN
    PERFORM pg_advisory_xact_lock_shared(20);
    RETURN true;
END $$;
CREATE VIEW integration.gated_todos WITH (security_invoker = true) AS
    SELECT todos.* FROM integration.todos WHERE integration.pass_gate();
GRANT SELECT ON integration.gated_todos TO authenticated, service_role;
INSERT INTO integration.todos (owner, title, done) VALUES
    ('` + alice + `', 'a', false), ('` + alice + `', 'b', false), ('` + alice + `', 'c', false),
    ('` + alice + `', 'finished', true), ('` + bob + `', 'd', false);
`

func TestThePageAndItsTotalSeeTheSameRowsDuringAWrite(t *testing.T) {
	const (
		insertion = "INSERT INTO integration.todos (owner, title) VALUES ('" + alice + "', 'late'), ('" + bob + "', 'late')"
		deletion  = "DELETE FROM integration.todos WHERE title IN ('c', 'd')"
	)
	tests := []struct {
		name      string
		role      string
		userID    string
		prefer    string
		page      string
		write     string
		wantRange string
	}{
		{name: "insert, first page", role: tables.RoleAuthenticated, userID: alice, prefer: "count=exact", page: "limit=2", write: insertion, wantRange: "0-1/3"},
		{name: "insert, last page", role: tables.RoleAuthenticated, userID: alice, prefer: "count=exact", page: "limit=2&offset=2", write: insertion, wantRange: "2-2/3"},
		{name: "insert, empty page", role: tables.RoleAuthenticated, userID: alice, prefer: "count=exact", page: "offset=10", write: insertion, wantRange: "*/3"},
		{name: "delete, last page", role: tables.RoleAuthenticated, userID: alice, prefer: "count=exact", page: "limit=2&offset=2", write: deletion, wantRange: "2-2/3"},
		{name: "delete, empty page", role: tables.RoleAuthenticated, userID: alice, prefer: "count=exact", page: "offset=10", write: deletion, wantRange: "*/3"},
		{name: "another user", role: tables.RoleAuthenticated, userID: bob, prefer: "count=exact", page: "limit=2", write: deletion, wantRange: "0-0/1"},
		{name: "another role", role: tables.RoleServiceRole, prefer: "count=exact", page: "limit=2", write: insertion, wantRange: "0-1/4"},
		{name: "estimate below the threshold", role: tables.RoleAuthenticated, userID: alice, prefer: "count=estimated", page: "limit=2", write: insertion, wantRange: "0-1/3"},
		{name: "without a total", role: tables.RoleAuthenticated, userID: alice, page: "limit=2", write: insertion, wantRange: "0-1/*"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := newClient(t, gatedFixture)
			pool := superuserPool(t)
			gate, err := pool.Acquire(t.Context())
			require.NoError(t, err)
			defer gate.Release()
			_, err = gate.Exec(t.Context(), "SELECT pg_advisory_lock(20)")
			require.NoError(t, err)
			headers := map[string]string{}
			if test.prefer != "" {
				headers["Prefer"] = test.prefer
			}
			read := client.withHeaders(test.role, test.userID, headers)

			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- read(http.MethodGet, "/gated_todos?done=is.false&order=id&"+test.page, "") }()
			waiting := assert.Eventually(t, func() bool { return someoneWaitsAtTheGate(t, pool) }, time.Second, 5*time.Millisecond)
			_, writeErr := pool.Exec(t.Context(), test.write)
			_, err = gate.Exec(t.Context(), "SELECT pg_advisory_unlock(20)")
			require.NoError(t, err)
			recorder := <-answered

			require.True(t, waiting, "the read never reached the gate")
			require.NoError(t, writeErr)
			assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			assert.Equal(t, test.wantRange, recorder.Header().Get("Content-Range"))
		})
	}
}

func TestAnEstimatedCountStopsBeingExactPastTheThreshold(t *testing.T) {
	// The handler of the tests answers at most 100 rows, which is also the threshold.
	client := newClient(t, `
		INSERT INTO integration.todos (owner, title) SELECT '`+alice+`', 'n' FROM generate_series(1, 5000);
		ANALYZE integration.todos`)
	read := client.withHeaders(tables.RoleServiceRole, "", map[string]string{"Prefer": "count=estimated"})

	recorder := read(http.MethodGet, "/todos?limit=1", "")

	assert.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Equal(t, "0-0/5000", recorder.Header().Get("Content-Range"), "the planner's estimate, not 101")
}

func superuserPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), os.Getenv(databaseURLVariable))
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func someoneWaitsAtTheGate(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var waiting bool
	err := pool.QueryRow(t.Context(), `
		SELECT EXISTS (SELECT FROM pg_locks
		               WHERE locktype = 'advisory' AND objid = 20 AND NOT granted
		                 AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`,
	).Scan(&waiting)
	return err == nil && waiting
}
