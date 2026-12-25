package handler

import (
	"context"
	"errors"
	"strings"
	"time"

	"gmha/internal/app"
	sqldomain "gmha/internal/domain/sqldiagnostic"
	mysqlapp "gmha/internal/mysql"
)

type userListRow struct {
	Username   string   `json:"username"`
	Host       string   `json:"host"`
	Locked     bool     `json:"locked"`
	Management bool     `json:"management"`
	Privileges []string `json:"privileges"`
}

var errReadOnlyUsers = errors.New("当前实例为只读节点，请刷新集群拓扑后选择主节点")

// Only use the fixed list query, never client-provided SQL or credentials.
func readPrimaryUsers(ctx context.Context, service *app.MySQLService, ip string, port int, configuredPrimary bool) ([]userListRow, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	accounts, err := service.AccountPresets(ctx)
	if err != nil {
		return nil, false, err
	}
	var cred mysqlapp.DiagnosticCredential
	for _, account := range accounts {
		if account.Enabled && account.Role == mysqlapp.AccountRoleMHA {
			cred = mysqlapp.DiagnosticCredential{Username: account.Username, Password: account.Password}
			break
		}
	}
	client := mysqlapp.DiagnosticClient{ConnectTimeout: 2 * time.Second}
	db, err := client.Open(sqldomain.Instance{MachineIP: ip, Port: port}, cred)
	if err != nil {
		return nil, false, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	defer conn.Close()
	var readOnly bool
	if err = conn.QueryRowContext(ctx, "SELECT @@GLOBAL.read_only").Scan(&readOnly); err != nil {
		return nil, false, err
	}
	if readOnly {
		// A configured MGR primary may be fenced. Never read a known secondary.
		var replica bool
		if !configuredPrimary || conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM performance_schema.replication_group_members WHERE member_id=@@server_uuid AND member_role='SECONDARY') OR EXISTS(SELECT 1 FROM performance_schema.replication_connection_configuration WHERE channel_name NOT IN ('group_replication_applier','group_replication_recovery') AND host<>'')`).Scan(&replica) != nil || replica {
			return nil, false, errReadOnlyUsers
		}
	}
	query, err := mysqlUserSQL("list", "", "", "", nil)
	if err != nil {
		return nil, false, err
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	users := make([]userListRow, 0)
	for rows.Next() {
		var user userListRow
		var marker, locked, privileges, management string
		if err = rows.Scan(&marker, &user.Username, &user.Host, &locked, &privileges, &management); err != nil {
			return nil, false, err
		}
		user.Locked = locked == "Y"
		user.Management = management == "Y"
		user.Privileges = []string{}
		if privileges != "" {
			user.Privileges = strings.Split(privileges, ",")
		}
		users = append(users, user)
	}
	return users, readOnly, rows.Err()
}
