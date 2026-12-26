# msu2-monitor

墨砺工作室 MSU2_MINI 0.96 寸 USB 小屏（160×80，ST7735S）的 Linux 系统监控程序，使用纯 Go 编写，无第三方依赖、无需 CGO。

小屏通过 USB CDC 虚拟串口接入，Linux 内核自带 `cdc_acm` 驱动，插入后出现 `/dev/ttyACM*`（VID:PID 为 `1a86:fe0c`），程序直接通过串口按原厂协议推送画面。

## 显示内容

- **第 1 页**：顶栏左侧为 CPU 温度（无温度传感器时显示 1 分钟平均负载），右侧为页码 `1/2` 和时间；下方大字显示 CPU 占用率（旁边 `L0.41` 为 1 分钟平均负载）和内存占用率（已用/总内存），各配进度条，低于 60% 为绿色、60%–85% 为黄色、85% 以上为红色。
- **第 2 页**：顶栏为局域网 IP（取不到时显示主机名）、页码和时间；上行/下行网速、CPU 温度、运行时间；底部为根分区 `/` 的磁盘占用率和剩余容量。
- **触摸切换**：轻触外壳上的触摸区（ADC 通道 9，单通道触摸按键，无坐标）并松开，在两页之间切换。

设备断开或尚未插入时，程序每 3 秒自动重新探测；重新插入后自动握手并恢复显示。

## 编译

需要 Go 1.24 或更高版本。串口部分使用 Linux 系统调用，仅支持 Linux。

```bash
cd msu2-monitor
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o msu2-monitor .
```

## 运行参数

| 参数 | 默认值 | 说明 |
|---|---|---|
| `-port` | 空 | 串口设备路径；为空时自动查找 `/dev/ttyACM*`、`/dev/ttyUSB*`，优先 `1a86:fe0c` |
| `-rotate` | `0` | 屏幕方向，`0` 或 `1`；画面上下颠倒时改为 `1` |
| `-interval` | `1200ms` | 刷新间隔，如 `1s`、`1.5s` |
| `-page` | `0` | 启动时显示的页面，`0` 为 CPU/内存页，`1` 为网络/磁盘页 |
| `-touch` | `true` | 是否启用触摸按键翻页 |
| `-preview-dir` | 空 | 把两页渲染成 `page1.png`、`page2.png` 保存到该目录后退出，不连接设备 |

前台运行示例：

```bash
sudo ./msu2-monitor -rotate 0 -interval 1200ms
```

## 部署为 systemd 服务

```bash
sudo install -m 0755 msu2-monitor /usr/local/bin/msu2-monitor
sudo cp msu2-monitor.service /etc/systemd/system/msu2-monitor.service
sudo systemctl daemon-reload
sudo systemctl enable --now msu2-monitor
```

查看日志：

```bash
journalctl -u msu2-monitor -f
```

修改方向或刷新间隔时，编辑 `/etc/systemd/system/msu2-monitor.service` 中的 `ExecStart`，然后执行 `sudo systemctl daemon-reload && sudo systemctl restart msu2-monitor`。

## 权限

程序需要读写串口设备。以 root 运行的 systemd 服务无需额外配置；普通用户运行时，可将用户加入 `dialout` 组，或添加 udev 规则：

```
SUBSYSTEM=="tty", ATTRS{idVendor}=="1a86", ATTRS{idProduct}=="fe0c", MODE="0660", GROUP="dialout"
```

## 文件说明

- `main.go`：参数解析、设备连接与重连、刷新与触摸翻页主循环
- `protocol.go`：握手、显示命令、像素流编码与整帧推送
- `serial_linux.go`：Linux 串口打开、读写与端口自动发现
- `metrics.go`：CPU、内存、负载、温度、网络、磁盘、运行时间、IP 采集
- `render.go`、`font.go`：页面布局、绘图与内置点阵字体
- `protocol_test.go`：协议编码与握手测试
- `msu2-monitor.service`：systemd 服务示例
