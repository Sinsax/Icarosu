# 第三方插件配置

内置插件的配置写在 `configs/core.yaml` 的 `plugins.<插件ID>` 段。

未来的第三方插件使用独立配置文件，放在本目录：

```text
configs/plugins/<plugin-id>.yaml
```

文件名去掉 `.yaml` 就是插件 ID；文件内容直接是该插件的配置映射（不需要再包一层 `config:`）：

```yaml
# 示例：configs/plugins/example.echo.yaml
prefix: "echo: "
enabled: true
```

- 查找顺序：先查 `core.yaml` 的 `plugins.<plugin-id>`，再查本目录的 `<plugin-id>.yaml`。
- 都找不到时由插件使用自己的默认配置。
- 本目录下的 `*.yaml` 属于本地配置，已被 `.gitignore` 忽略；只有本 README 被跟踪。
- 不要把真实 API Key、token 或个人隐私写进跟踪的模板文件。
