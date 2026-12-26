// Package config 提供 core/providers/plugins 分离的新版配置加载与校验。
//
// 文件组织：
//   - types.go    配置结构体
//   - defaults.go Default() 默认配置
//   - load.go     配置加载与严格解析
//   - providers.go Provider 解析与 LLM/VLM 选择
//   - plugins.go  内置/第三方插件配置读取
//   - redact.go   敏感字段脱敏
package config
