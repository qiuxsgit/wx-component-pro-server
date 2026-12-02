package database_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

func TestIsDuplicateKeyMatchesIndexName(t *testing.T) {
	dupPrimary := &mysql.MySQLError{
		Number:  1062,
		Message: "Duplicate entry '42' for key 'component_secret.PRIMARY'",
	}
	dupBusiness := &mysql.MySQLError{
		Number:  1062,
		Message: "Duplicate entry 'wxapp-verify_ticket' for key 'component_secret.uk_component_secret'",
	}

	cases := []struct {
		name  string
		err   error
		index string
		want  bool
	}{
		{name: "业务唯一键命中", err: dupBusiness, index: "uk_component_secret", want: true},
		{name: "主键冲突不得误判成业务键", err: dupPrimary, index: "uk_component_secret", want: false},
		{name: "主键命中", err: dupPrimary, index: "PRIMARY", want: true},
		{name: "被包装后仍可识别", err: fmt.Errorf("repo.Insert: %w", dupBusiness), index: "uk_component_secret", want: true},
		{name: "非重复键错误", err: &mysql.MySQLError{Number: 1146, Message: "Table doesn't exist"}, index: "uk_component_secret", want: false},
		{name: "普通错误", err: errors.New("boom"), index: "uk_component_secret", want: false},
		{name: "nil", err: nil, index: "uk_component_secret", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := database.IsDuplicateKey(tc.err, tc.index); got != tc.want {
				t.Fatalf("IsDuplicateKey() = %v, want %v", got, tc.want)
			}
		})
	}
}
