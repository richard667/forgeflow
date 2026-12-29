# Conformance Tests（黑盒契约测试）

本目录存放 [docs/specs/](../docs/specs/README.md) 中各份 Spec 对应的端到端黑盒证明。

## 目录结构

```text
conformance/
  harness/                 # 共享测试脚手架：编译/拉起真实服务进程、分配独立端口、重置测试库/临时目录、通用 HTTP/CLI 断言
  spec001_<slug>/          # 与 docs/specs/001-<slug>.md 一一对应（连字符换下划线）
    <slug>_test.go         # 表驱动或分场景黑盒测试，函数名含 TestSpec001_B1_... 或表列含 spec: "B1"
    testdata/              # 静态输入 fixture（JSON / YAML 等，禁止在代码中动态拼复杂配置）
```

## 运行方式

```sh
# 运行全部黑盒契约测试
make conformance

# 仅运行单个 Spec
go test -v ./conformance/spec001_<slug>/...
```

完整编写规范、编号映射与 CI 校验规则见 [docs/specs/IMPLEMENTATION.md](../docs/specs/IMPLEMENTATION.md)。
