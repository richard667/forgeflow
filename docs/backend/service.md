```go
package service

import (
	"sync"

	"<module>/service/role"
	"<module>/service/rule"
)

// Registry 聚合所有业务领域服务接口。
type Registry struct {
	Rule rule.RuleService
	Role role.RoleService
}

var (
	once sync.Once
	s    *Registry
)

// Init 在 main 中初始化所有领域服务单例（子服务内部通过 config.Get() 读取配置）。
func Init() {
	once.Do(func() {
		s = &Registry{
			Rule: rule.NewRuleService(),
			Role: role.NewRoleService(),
		}
	})
}

// Get 获取服务聚合单例；未 Init 时返回 nil。
func Get() *Registry { return s }

// SetForTest 仅用于单元测试替换服务实现，返回恢复函数（defer reset()）。
// 使用该函数的单测不要开启 t.Parallel()。
func SetForTest(mock *Registry) (reset func()) {
	prev := s
	s = mock
	return func() { s = prev }
}
```
