# 喵看 Android（手机端先行）

最小壳：Java 单 Activity + 全屏 WebView，Go 后端经 gomobile
打进进程内（`../mobile/`），前端与 Windows 版共用 `../web/`。

## 构建

```sh
./build.sh   # 产物: ../release/MeowWatch-android-test1.apk
```

不用 Gradle。工具链在 `~/workspace/tools/`：Temurin JDK 17、
Android platform 34 / build-tools 34.0.0、NDK r26d、gomobile。
脚本依次：拷贝 `web/` → `mobile/webassets/`（生成物，勿手改）→
`gomobile bind`（arm64, api 28）→ aapt2 → javac → d8 →
zipalign → apksigner。

`mobile/` 是独立 Go module（go 1.26 + x/mobile），根 module
（Windows 版，go 1.23）不受影响。

## 签名

`meowwatch-release.keystore` + `keystore.txt`（密码）。
**后续所有更新必须用同一把钥匙签**，否则手机上无法覆盖安装。
钥匙丢了只能卸载重装（数据清零）。务必备份这两个文件。

## 现状（test1）

- minSdk 28（Android 9）/ targetSdk 34，仅 arm64
- 配置存 app 私有目录（files/），经 `LITV_CONFIG_DIR` 注入
- 未做：TV 焦点层、WebView 内核降级（color-mix 等）、
  在线更新通道、触控适配打磨、横屏播放优化
