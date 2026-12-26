// Package configs 嵌入配置模板，供 `icarosu config init` 在任意目录初始化配置。
package configs

import _ "embed"

//go:embed core.example.yaml
var CoreExample []byte

//go:embed providers.example.yaml
var ProvidersExample []byte

//go:embed plugins/README.md
var PluginsREADME []byte
