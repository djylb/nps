# 站点与 HTTP

这些功能用在“域名转发”上（个别也用于 TCP、UDP 隧道）。字段在网页里的位置见[管理页面说明](/reference/web-ui.md)，操作步骤见[域名转发](/guide/tunnels/domain-forwarding.md)。

## 自动证书

在“证书来源”里选择。选中后，nps 为这个域名自动申请并续签 HTTPS 证书。要求 nps 监听 80 或 443 端口，并且这两个端口能从公网访问。证书颁发机构、邮箱和缓存位置用 `ssl_ca`、`ssl_email`、`ssl_path` 设置；`force_auto_ssl=true` 时对所有域名强制申请，见[服务端配置](/reference/server-config.md)。证书和 HTTPS 的整体用法见[HTTPS 与反向代理](/guide/server/https-and-proxy.md)。

## 自动 HTTPS (308)

开启后，浏览器用 http 访问会被 308 跳转到 https，请求方法和内容保持不变。

## 自动修复 CORS

开启后，把当前请求的 `Origin` 写进响应头，避免浏览器报跨域错误。后端已经返回 `Access-Control-Allow-Origin` 时不会覆盖。

## TLS 直通（由后端解密）

在“HTTPS 处理方式”里选择。按首个 TLS 握手里的域名（SNI）分流，nps 不解密，数据原样交给后端，由后端完成握手和证书校验。

## TLS 终止（解密转发）

在“HTTPS 处理方式”里选择。按 SNI 分流，在 nps 完成 TLS 握手并用这里配置的证书，再把解密后的明文原样转给后端。只做解密传输，不做应用层处理。

## Proxy Protocol

向后端传递访问者真实 IP 的协议，后端要支持。TCP 隧道、UDP 隧道和域名转发都可以设置：关闭、V1（字符串格式）、V2（二进制格式）。

UDP 隧道还可以选 PROXY 头加在哪些包前：默认只加在每个会话的第一个包前；开启 `proxy_protocol_each` 后每个 UDP 包都带 PROXY 头，符合 PROXY v2 规范。

## 修改 Host

内网站点需要的 `Host` 可能和公网域名不同。在“请求域名信息修改”里填写，nps 会把发往后端的请求的 `Host` 改成这个值。

## 请求头与响应头修改

“请求头部信息修改”和“返回头部信息修改”里，一行写一条 `名称: 值`，值里可以使用变量，写法是 `${变量名}`：

```
X-Original-URL: ${scheme_host}${request_uri}
X-Client-IP: ${remote_ip}
```

名称写 `名称: ${unset}` 表示删除该头。变量名写错或不认识时，那一行会被忽略并在日志里提示。

下面的变量在请求头、响应头和重定向地址里都能用：

| 变量 | 含义 |
| --- | --- |
| `${scheme}` | `http` 或 `https` |
| `${ssl}`、`${forwarded_ssl}` | 请求走 TLS 为 `on`，否则 `off` |
| `${https}` | 走 TLS 为 `on`，否则为空 |
| `${host}` | 不带端口的小写主机名 |
| `${http_host}`、`${request_host}` | 原始 `Host` 头 |
| `${scheme_host}` | 协议加主机，如 `https://www.example.com` |
| `${request_method}` | 请求方法 |
| `${request_uri}` | 原始请求路径加查询串 |
| `${uri}`、`${request_path}` | 解码后的路径，不含查询串 |
| `${args}`、`${query_string}` | 查询串，不含 `?` |
| `${is_args}` | 有查询串时为 `?` |
| `${remote_addr}` | 访问者地址，带端口 |
| `${remote_ip}`、`${remote_port}` | 访问者 IP、端口 |
| `${peer_addr}`、`${peer_port}` | 直接连到 nps 的对端地址、端口 |
| `${server_addr}` | 请求进来的本地地址 |
| `${server_port}`、`${server_port_http}`、`${server_port_https}`、`${server_port_http3}` | 当前、HTTP、HTTPS、HTTP/3 监听端口 |
| `${forwarded_proto}`、`${forwarded_host}` | 访问者看到的协议、主机 |
| `${proxy_add_x_forwarded_for}` | 原有的 `X-Forwarded-For` 加上当前对端地址 |
| `${proxy_add_forwarded}` | 原有的 `Forwarded` 加上本跳 |
| `${http_头名}` | 请求头的值，`-` 写成 `_`，如 `${http_user_agent}`、`${http_upgrade}`、`${http_range}` |
| `${cookie_名}`、`${arg_名}` | 某个 Cookie、某个查询参数的值 |
| `${origin}`、`${user_agent}` | 请求头 `Origin`、`User-Agent` |
| `${date}`、`${timestamp}`、`${timestamp_ms}`、`${msec}`、`${time_iso8601}`、`${time_http}` | 当前时间的各种写法 |

只在响应头里有值的变量（请求头和重定向里为空）：

| 变量 | 含义 |
| --- | --- |
| `${status}` | 后端响应状态行，如 `200 OK` |
| `${status_code}` | 状态码，如 `200` |
| `${content_length}` | 响应体长度，未知为 `-1` |
| `${content_type}`、`${via}` | 响应头 `Content-Type`、`Via` 的值 |
| `${upstream_http_头名}` | 后端响应头的值 |

## 自定义重定向地址

“重定向地址”填写后，匹配的请求会得到 307 临时重定向。地址里可以使用上面的变量：

```
https://www.example.com${request_uri}
```

## URL 路由与 URL 重写

“URL 路由”让一个域名下不同路径转发到不同目标：可写前缀、`= ` 精确、`^~ ` 前缀、`~ ` 或 `~* ` 正则，留空即 `/`。次序与写法见[域名转发](/guide/tunnels/domain-forwarding.md#url-路由与次序)。

“转发到后端的路径”（`path_rewrite`）是一个模板，写出发往后端的整条路径；留空即保持原路径。nps 会加上 `X-Original-Path` 请求头，告诉后端原始路径。查询串保留。模板里可用：

| 变量 | 含义 | 适用 |
| --- | --- | --- |
| `${path}` | 规范化后的请求路径 | 全部 |
| `${suffix}` | 匹配的前缀之后的部分，非空时以 `/` 开头；紧跟在 `/` 后时两个 `/` 合为一个 | 前缀、`^~`；精确时为空 |
| `$1`-`$9`、`${1}`、`${名称}` | 正则的捕获组 | 正则 |
| `$$` | 一个 `$` | 全部 |

模板须以 `/`、`${path}` 或 `${suffix}` 开头，结果不以 `/` 开头时补一个；用了该类型没有的变量时保存失败。例如：

| URL 路由 | 模板 | 请求 | 到达后端 |
| --- | --- | --- | --- |
| `/api/` | `${suffix}`（去掉前缀） | `/api/x?q=1` | `/x?q=1` |
| `/api/` | `/v2${suffix}`（换前缀） | `/api/x` | `/v2/x` |
| `/` | `/app${path}`（加前缀） | `/x` | `/app/x` |
| `= /xml` | `/path/list.xml` | `/xml` | `/path/list.xml` |
| `~ ^/api/(v\d+)/(.*)$` | `/internal/$1/$2` | `/api/v1/users` | `/internal/v1/users` |
| `~ ^/u/(?P<id>\d+)` | `/users/${id}` | `/u/42` | `/users/42` |

0.35.6 及以前，前缀记录的 `path_rewrite` 是“替换前缀的内容”。升级后已存的记录和导入的配置自动转换：前缀记录 `V` 变为 `V${suffix}`，精确记录不变，正则记录不变，原值中的 `$` 转为 `$$`；结果与原来相同。旧版 npc 上报的域名也按此转换。

## 泛域名

域名写成 `*.proxy.com`，`a.proxy.com`、`b.proxy.com` 等都会转发到同一目标。已有记录的具体域名（如 `a.proxy.com`）只用自己的记录，除非泛域名记录开启了“应用到所有子域”。

## 站点保护

给域名转发设置“密码认证”（一行一个 `用户名=密码`），访问者要用 HTTP Basic 认证输入正确的账号密码才能访问。适合保护开发、测试环境。

## 负载均衡

域名转发和 TCP 隧道的“目标”分行填写多个地址即可。按加权轮询分配连接，同一个地址写几次，权重就是几。配合[健康检查](/guide/tunnels/health-check.md)可以自动摘除故障目标；nps 自己拨号连续失败的目标也会被暂时剔除，一段时间后重新尝试。

## 自定义错误页

域名转发返回的错误页可以替换：`error_page` 指定错误页文件（默认 `web/static/page/error.html`），`error_page_time_limit`、`error_page_flow_limit` 可分别指定到期和超流量时的页面。错误页是单个 HTML 文件，不能另带图片等静态文件。
