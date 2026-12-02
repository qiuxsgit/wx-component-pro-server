package database

import (
	"errors"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// duplicateEntryCode 是 MySQL 的重复键错误码。
const duplicateEntryCode = 1062

// IsDuplicateKey 判断 err 是否为指定唯一键的重复冲突。
//
// 必须比对索引名：1062 本身**不区分**是 PRIMARY 还是业务唯一键。
// 只看错误码就把任意 1062 当成某个业务键冲突，会把真实的主键冲突吞掉，
// 变成难查的"数据莫名不存在"。
func IsDuplicateKey(err error, indexName string) bool {
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) || myErr.Number != duplicateEntryCode {
		return false
	}
	return indexName != "" && strings.Contains(myErr.Message, indexName)
}
