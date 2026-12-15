---
name: source-code-audit
description: 大型白盒源码审计工作流：先用 fd/rg 建路由与依赖图，再按语言危险 Sink 清单定向 grep 并回溯用户可控入口，最后用最小 PoC 验证。严禁逐文件通读全仓耗光上下文窗口。拿到源码仓库或需要代码审计时使用。
---

# 白盒源码审计 Playbook

适用于已拿到源码目录或仓库的 CTF / 授权渗透题。**先建模再定向搜索，不逐文件通读大仓库。**

## 第一步：快速建图，不读全文

```bash
# 目录与规模
fd -t f | wc -l; ls -la
# 路由与入口
rg -n --hidden -g '!node_modules' -g '!vendor' 'route|@app\.|RequestMapping|HandleFunc|router\.|addRoute' . | head -50
# 依赖与框架指纹
fd -e xml -e json -e toml -e txt | rg 'pom.xml|package.json|go.mod|requirements.txt|composer.json'
```

输出并记录：语言/框架、路由表、认证中间件、关键模块。依赖清单决定后续 Sink 清单。
**反模式**：`逐文件读取` 大仓库会迅速耗光上下文窗口；只读命中文件与调用链上下文。

## 第二步：按语言 Sink 清单定向 grep

先搜危险 Sink，再回溯参数是否可控、鉴权是否缺失：

- **通用**：`eval`、`exec`、`system`、`subprocess`、`unserialize`、`readObject`、`render_template_string`、`include`/`require`。
- **Java**：`ObjectInputStream`/`readObject`/`XMLDecoder`、`SpelExpressionParser`、`Ognl`、`InitialContext.lookup`、MyBatis `${}`。
- **PHP**：`include`/`require`、`unserialize`、`extract`、`parse_str`、`file_put_contents`、`allow_url_include`。
- **Python**：`render_template_string`、`pickle.loads`、`yaml.load`、`eval`/`exec`、`os.system`/`subprocess`。
- **Go**：`filepath.Join`、`http.Get`/`NewRequest`、`text/template`、`exec.Command`、`os.Open`。
- **Node.js**：`merge`/`cloneDeep`/`__proto__`、`vm2`/`ejs.render`/`handlebars`、`child_process`。

常用：

```bash
fd -e java -e php -e py -e go -e js | head
rg -n --hidden -g '!node_modules' -g '!vendor' '危险 sink 正则' .
```

## 第三步：污点回溯与最小 PoC

1. 对每个命中 Sink，用 `rg` 查参数来源（`req.GET`、`params`、`body`、上传、Header）确认用户可控。
2. 沿调用链回溯到路由入口，判断鉴权、过滤、编码是否可绕过。
3. 写最小 PoC：一次请求或最小输入触发目标行为；其余同类 Sink 批量记录再逐一确认。
4. 结论按「Sink → 入口 → 可控证据 → PoC 信号」记成 fact。

## 验证标准

- 命中 Sink 的参数可追溯到未过滤的用户输入，且 PoC 返回预期执行/读取/回连信号。
- 无命中的线索要注明搜索关键词与范围，避免重复扫同一模块。
