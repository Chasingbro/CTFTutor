---
name: web-deser-expr
description: CTF 反序列化与模板/表达式注入（SSTI/SpEL/OGNL/JNDI）排查 SOP。遇到序列化数据或模板引擎渲染题面时使用。
---

# 反序列化与模板/表达式注入排查 Playbook

适用于 CTF 授权靶机（`task_scope` 内）存在对象反序列化入口、模板引擎渲染点或动态表达式求值场景的题目。

## 触发条件

- Cookie、请求体或参数中出现序列化特征：Java（`rO0AB` / `AC ED 00 05`）、PHP（`O:4:"..."` / `a:2:{...}`）、Python（pickle Base64）、Node.js（`node-serialize` / JSON 反序列化）。
- 题目使用 Jinja2、Twig、Freemarker、Velocity、Thymeleaf、Smarty、Pug、EJS 等模板引擎，或 Spring SpEL、Struts OGNL、EL、JNDI 查表。

## 第一步：确认语言、引擎与可控边界

1. 优先从源码或依赖清单确认具体模板引擎与类库版本，记录为 `record_fact`。
2. 无源码时通过最小化无害算术探针区分模板语法与沙箱配置（如双花括号、美元花括号、井号花括号的回显差异）。
3. 明确输入经过哪些过滤器、黑名单或长度限制，避免在过滤层之前盲目试错。

## 第二步：分类排查路径

- **模板与表达式（SSTI / SpEL / OGNL）**：
  - 确认上下文暴露的内置对象与可用属性，检查是否开启严格沙箱模式。
  - 若存在字符黑名单，先验证编码、属性拼接或上下文变量传参是否绕过过滤。
- **反序列化（Java / PHP / Python / Node.js）**：
  - Java：先核对 `pom.xml` 或 `WEB-INF/lib/` 里的依赖列表，确认是否存在已知可用调用链（如 CommonsCollections、CommonsBeanutils、Jackson、Fastjson），不要猜测不存在的依赖。
  - PHP：梳理源码中类的魔术方法（`__destruct`、`__wakeup`、`__toString`、`__call`），从入口到目标方法绘制 POP 调用链，注意 `phar://` 流封装触发点。
  - Python / Node.js：确认反序列化器类型与白名单限制，检查自定义还原钩子。

## 第三步：验证与常见坑

- 报错回显只说明输入进入了解析器，必须拿到确定性读取结果或通过 `run_probe` / `submit_flag` 验证。
- 常见坑：URL 编码或 Base64 填充丢失导致序列化流损坏；无回显场景误判为失败；黑名单拦截了单个关键字而非整个入口。
