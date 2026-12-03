# 参与贡献

请阅读工作区的贡献指南：<https://gitee.com/qiuxsgit/wx-component-pro-workspace/blob/master/CONTRIBUTING.md>

本仓库的质量门控：

```bash
gofmt -l .            # 必须没有输出
go vet ./...
golangci-lint run
go test ./...
```
