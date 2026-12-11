package database

import (
	"slices"

	"gorm.io/gorm"
)

// IsPostgres 判断当前连接是否为 PostgreSQL。
func IsPostgres(db *gorm.DB) bool { return db.Dialector.Name() == "postgres" }

// WhereEmail 按邮箱查询，不区分大小写（决策 D14）。
// MySQL 的排序规则本身不区分大小写，直接比较以使用原有索引；PostgreSQL 按小写比较，对应小写邮箱索引。
func WhereEmail(db *gorm.DB, email string) *gorm.DB {
	if IsPostgres(db) {
		return db.Where("lower(email) = lower(?)", email)
	}
	return db.Where("email = ?", email)
}

// SortByIDs 在事务中按 ids 的顺序把 sort 设为 1、2、3…，m 为模型指针。
// 有不存在或重复的 ID 时不修改并返回 false。不用影响行数判断：MySQL 中值未变化时影响行数为 0。
func SortByIDs(db *gorm.DB, m any, ids []int64) (bool, error) {
	uniq := slices.Clone(ids)
	slices.Sort(uniq)
	if len(slices.Compact(uniq)) != len(ids) {
		return false, nil
	}
	ok := true
	err := db.Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(m).Where("id IN ?", ids).Count(&n).Error; err != nil {
			return err
		}
		if ok = n == int64(len(ids)); !ok {
			return nil
		}
		for i, id := range ids {
			if err := tx.Model(m).Where("id = ?", id).Update("sort", i+1).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return ok, err
}

// NextSort 新记录排在最后时的 sort 值。
func NextSort(db *gorm.DB, m any) (int, error) {
	var n int
	err := db.Model(m).Select("COALESCE(MAX(sort), 0)").Scan(&n).Error
	return n + 1, err
}
