package service

import (
	"sync"

	"github.com/richard667/forgeflow/service/agent"
	"github.com/richard667/forgeflow/service/assistant"
	"github.com/richard667/forgeflow/service/health"
	"github.com/richard667/forgeflow/service/project"
	"github.com/richard667/forgeflow/service/run"
	"github.com/richard667/forgeflow/service/skill"
	"github.com/richard667/forgeflow/service/user"
	"github.com/richard667/forgeflow/service/worker"
	"github.com/richard667/forgeflow/service/workflow"
)

// Registry 聚合所有业务领域服务接口。
type Registry struct {
	Health    health.HealthService
	User      user.UserService
	Project   project.ProjectService
	Workflow  workflow.WorkflowService
	Run       run.RunService
	Skill     skill.SkillService
	Worker    worker.WorkerService
	Agent     agent.AgentService
	Assistant assistant.AssistantService
}

var (
	once sync.Once
	s    *Registry
)

// Init 在 main 中初始化所有领域服务单例（子服务内部通过 config.Get() 读取配置）。
func Init() {
	once.Do(func() {
		userSvc := user.NewUserService()
		workerSvc := worker.NewWorkerService()
		projectSvc := project.NewProjectService(workerSvc)
		runSvc := run.NewRunService(workerSvc)
		s = &Registry{
			Health:    health.NewHealthService(runSvc.EnsureRecovered, userSvc.EnsureSeedAdmin),
			User:      userSvc,
			Project:   projectSvc,
			Workflow:  workflow.NewWorkflowService(),
			Run:       runSvc,
			Skill:     skill.NewSkillService(),
			Worker:    workerSvc,
			Agent:     agent.NewAgentService(),
			Assistant: assistant.NewAssistantService(workerSvc, projectSvc),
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
