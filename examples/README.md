# Mini-Go 示例

每个 `.mgo` 文件都是独立程序。在仓库根目录按文件运行，或用 `make test-examples` 运行全部示例。

```bash
go run ./cmd/mini-go run examples/basics/hello.mgo
```

| 主题 | 示例 |
| --- | --- |
| 基础 | [函数与输出](basics/hello.mgo) · [闭包计数器](basics/closure.mgo) · [接口与方法](basics/interfaces.mgo) · [泛型去重](basics/generics.mgo) |
| 数据 | [统计词频并排序](data/word_count.mgo) · [逐行汇总 CSV](data/csv.mgo) · [JSON 编解码](data/json_roundtrip.mgo) |
| 文本 | [字符串与正则捕获](text/strings_and_regexp.mgo) · [用嵌入的模板渲染小票](text/receipt.mgo)（[模板](text/receipt.tmpl)） |
| 时间 | [解析时长与时间运算](time/parse_duration.mgo) |
| 错误处理 | [包装与识别校验错误](errors/validation.mgo) · [捕获 panic](errors/panic_recover.mgo) · [defer 清理顺序](errors/defer_cleanup.mgo) |
| 并发 | [等待任务结果](concurrency/join.mgo) · [通道流水线](concurrency/pipeline.mgo) · [取消生产者](concurrency/cancel.mgo) · [main 返回时的后台任务](concurrency/main_return.mgo) |
| 嵌入资源 | [编译时嵌入配置](embed/config.mgo) 使用同目录的 [config.json](embed/config.json) |
| VM 汇编 | [查找字节与源码回退](asm/index_byte.mgo) |
