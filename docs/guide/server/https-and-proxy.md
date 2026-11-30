# HTTPS 与反向代理

用域名访问内网网站（“域名转发”）时，HTTPS 有三种做法：让 nps 自己提供 HTTPS，让内网的后端自己处理 HTTPS，或者在 nps 前面放 Nginx、Caddy 之类的反向代理。选哪种取决于证书放在哪里。域名转发本身怎么建，见[域名转发](/guide/tunnels/domain-forwarding.md)。

## NPS 直接提供 HTTPS

1. 在 `nps.conf` 里确认 `https_proxy_port=443`（或其他端口，发布包自带的配置已开启，`0` 为关闭），改过需要重启 nps。
2. 在网页“域名转发”里添加或修改域名，填写“HTTPS 证书（pem格式）”和“HTTPS 密钥（key格式）”：可以是文本内容，也可以是文件路径（相对路径以 nps 的运行目录为基准；`ssl_cache_reload` 大于 0 时按这个周期检测文件变化，无需重启）。Docker 用户请用硬链接而不是软链接。

新增或编辑域名时，如果已有条目的证书覆盖该域名，页面会提示可复用的证书。管理员可看到所有客户端的证书，普通用户只看到自己客户端的。

证书处理优先级：

1. 域名自己的证书
2. 默认证书（`https_default_cert_file`、`https_default_key_file`）；只用于已配置且被其覆盖的域名
3. TLS 直通，由后端处理 HTTPS（见下一节）

过期证书不再使用。

### 自动证书

在域名的“证书来源”里选“自动证书”后，如果 nps 监听 80 或 443，会自动申请并续签（证书机构需要从公网访问你的 80 或 443 端口来验证域名）。相关配置：`ssl_email`、`ssl_ca`（`LetsEncrypt`、`ZeroSSL`、`GoogleTrust`）、`ssl_zerossl_api`、`ssl_path`。`force_auto_ssl=true` 强制所有域名自动申请，需自行确保 80、443 可达。申请成功或失败都会在日志里留下 `cert_issued`、`cert_failed` 事件，失败时怎么查见[排错](/guide/server/troubleshooting.md)。

## 由后端处理 HTTPS

证书放在内网的后端上时，在网页域名转发的添加或编辑页，把 **“HTTPS 处理方式”** 选为“TLS直通”，**“目标类型 (HTTP/HTTPS)”** 选 HTTPS。nps 只按域名（SNI）分流，数据原样转给后端，不解密，所以后端必须自己配置证书。多个站点共用同一证书和 IP 时，建议后端关闭 HTTP/2。

“HTTPS 处理方式”还可以选“TLS终止”：nps 只处理 TLS 握手，把解密后的数据转给后端。

## Nginx 反向代理 NPS

修改 `nps.conf`，避免与 Nginx 冲突：

```ini
http_proxy_port=8010
https_proxy_port=0
x_nps_http_only=password
```

```nginx
server {
    listen 80;
    listen 443 ssl;
    server_name _;

    ssl_certificate /etc/ssl/fullchain.pem;
    ssl_certificate_key /etc/ssl/key.pem;

    location / {
        proxy_pass http://127.0.0.1:8010;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $http_connection;
        proxy_set_header Host $http_host;

        # 这里填 nps.conf 中 x_nps_http_only 的值
        proxy_set_header X-NPS-Http-Only "password";
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        proxy_redirect off;
        proxy_buffering off;
    }
}
```

`X-NPS-Http-Only` 让 nps 信任该代理、避免自动跳转 https；`X-Real-IP` 和 `X-Forwarded-For` 传递真实 IP；`X-Forwarded-Proto` 告诉 nps 浏览器用的是 https，网页登录的 Cookie 因此带上 `Secure`，只在 https 下发送。前面有反代或端口映射时，用 `http_proxy_access_port`、`https_proxy_access_port` 设置页面生成链接使用的对外端口。

## Caddy 反向代理 NPS

```Caddyfile
nps.example.com {
    reverse_proxy 127.0.0.1:8010 {
        header_up X-NPS-Http-Only "password"
    }
}
```

把管理界面放在子路径（`/nps`）时，先设置 `web_base_url=/nps`：

```Caddyfile
example.com {
    handle /nps* {
        reverse_proxy 127.0.0.1:8081
    }
}
```

## Web 管理界面使用 HTTPS

```ini
web_open_ssl=true
web_cert_file=conf/server.pem
web_key_file=conf/server.key
```

然后访问 `https://公网IP:web_port`。

## 关闭代理功能

端口设为 `0` 或留空即不启动：

```ini
http_proxy_port=0
https_proxy_port=0
http3_proxy_port=0
```

## 获取真实 IP

`http_add_origin_header=true` 时，域名转发在请求头注入 `X-Forwarded-For` 和 `X-Real-IP`。后端支持时也可以开启 [Proxy Protocol](/reference/features-http.md)。

访问者自己发来的 `Forwarded`、`X-Forwarded-For`、`X-Forwarded-Host`、`X-Forwarded-Proto`、`X-Forwarded-Port`、`X-Real-IP` 可以随意伪造，nps 只在连接来自 `trusted_proxy_ips`（默认 `127.0.0.1`）或带有正确的 `X-NPS-Http-Only` 时保留它们，其他来源一律丢弃；开了 `http_add_origin_header` 时，再按 nps 看到的连接重新写入 `X-Forwarded-For`、`X-Real-IP`、`X-Forwarded-Proto` 和 `X-Forwarded-Host`。nps 前面有 CDN 或不在本机的反向代理时，把它们的地址（支持网段）加进 `trusted_proxy_ips`，否则后端看到的访问者 IP 是代理的地址，协议和域名也是 nps 自己看到的那一跳。

HTTP、HTTPS、HTTP/3 任一端口监听失败（常见原因是端口被占用）时，域名转发整体不启动，错误写在日志里，其他功能照常运行。HTTP/3 的细节见[HTTP 功能](/reference/features-http.md)。
