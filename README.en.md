# 喵看 (MeowWatch)

[简体中文](README.md) · **English**

> A tiny Windows player for binge-watching: one single file, no install, just double-click and watch.
> The sources and the look are yours to manage — the author only keeps the source list up to date ~

MeowWatch is a lightweight video aggregation player for Windows. The whole app is
**a single ~7.9 MB exe**: it doesn't bundle a browser (it uses the WebView2 engine
that ships with Windows), needs no Node, no deployment — download it, double-click, done.
The face of the app is the author's own sunglasses-wearing cat; the window icon is a black-and-white cat paw.

It is only an aggregation and playback tool: **it stores and distributes no video content itself**.
What you watch and which sources you use are entirely added and managed by you.

Repository: https://github.com/sdzwwwghb2019/miaokan

## Preview

<img width="1280" height="831" alt="界面" src="https://github.com/user-attachments/assets/fc4c6b70-a1c9-4830-b7a2-6d0e6c3b1666" />


## What it does

- **Aggregated search**: all your sources searched at once, results merged into one poster wall.
  If a source stays silent, it is labelled with a short human note ("no response", "nothing here") —
  never a wall of raw error codes in your face.
- **Category browsing**: flip through each source's own categories (movies / series / anime / variety…) at your own pace.
- **Line probing — it picks a working line for you**: when you open a title, it quietly tests every playback line.
  Working lines float to the top and the first working one is selected by default;
  dead lines sink to the bottom, greyed out and marked "· no response"
  (they are never blocked — you can still click one if you insist).
- **A line dying mid-playback is no big deal**: the error hint carries a "Switch to line N" button —
  one click jumps to a healthy line, **same episode, playback position carried over**, no need to go back and re-pick.
- **A proper player**: resume where you left off, auto-play the next episode, playback speed,
  a configurable skip-intro, and true full screen (fills the whole monitor, not just the window).
- **Your home page, three ways**: Hot picks (Douban-style hot list, at most 10 titles across movies + series, click to search) /
  your own photos (upload 1–6 images and let them slowly rotate on the home page) / nothing at all — plus "Continue watching".
- **Favorites**: keep what you like, all stored locally. No account, ever.
- **Config backup**: sources, favorites, settings and home photos export to a single zip in one click;
  import it on a new PC and everything is back. Before importing, your current config is auto-saved aside first, just in case.
- **Theming**: 8 preset color schemes plus a custom color, in both dark and light.
  Switching a theme re-skins the whole window — background, panels and inputs are all derived from the accent color.
- **A clean, frameless window**: left sidebar navigation and no system title bar — the frame melts into the UI.
  Drag the empty areas to move it, double-click to maximize; minimize / maximize / close live in the top-right of the UI itself.
- **Care Mode**: bigger text, bigger buttons, brighter muted text — easy on the eyes.
  A **heart button** at the bottom of the sidebar toggles it: a red heart when off, a glowing pink one when on;
  three levels — **Light / Medium / Heavy** — chosen in Settings.
  Everyone deserves an easy way to enjoy their shows; this mode was made with parents and grandparents in mind.
- **Nothing lingers in the background**: single process — close the window and it is fully gone.
  No tray residency, no auto-start; **no accounts, no ads, no statistics, no telemetry**.
  Your data stays on your own computer.

## Quick start

1. Download the latest `喵看.exe` from [Releases](https://github.com/sdzwwwghb2019/miaokan/releases)
2. Double-click it. That's it (portable build; if an installer is published instead, just follow the wizard)
3. Search for a title on the home page, or start from the hot picks ~

Good to know:

- Requirements: Windows 10 / 11 with the WebView2 runtime (most PCs already have it via Edge;
  if the app won't open, install "Microsoft Edge WebView2 Runtime" from Microsoft's site).
- The exe is unsigned, so SmartScreen may stop it the first time — click "More info" → "Run anyway".
- Your config, favorites and settings live in `%APPDATA%\LiteV\config.json`;
  for backups or a new PC, use the "Config backup" export / import in the Source Management page instead of copying files by hand.

## Source management: the sources are yours

MeowWatch has **no sources hard-coded into the program**. Everything is managed by you on the Source Management page:

- **Subscriptions**: sources are managed in groups called subscriptions. Add as many subscription URLs as you like and refresh them in one click;
  any subscription can be deleted — including the official default one, no hard feelings.
  The author maintains a single default subscription file (the `vod.json` in this repo);
  an edit on the web plus a subscription refresh on your side is all it takes — **new sources never require a new app release**.
- **The official default subscription**: 8 sources out of the box (Wujin / Feifan / Baidu Cloud / Hongniu / cxkjg / 360 Resources / iQiyi Collection / Modu).
  Delete them, disable them — and bring them back any time with "Restore default subscription".
- **Per-source switches**: every source a subscription brings in can be enabled / disabled individually.
- **Add your own sources**: a name plus an endpoint URL (standard Apple-CMS API) is all it takes.
- **"Restore default subscription"**: if the official default subscription is gone (or switched off), this button lights up;
  one click brings it back. While it is present and enabled, the button stays grey.
  It only ever touches the official one — never your own subscriptions or sources.
- **"Reset source settings"**: empties the little warehouse — every subscription and every source you added yourself, **cleared to completely empty,
  and the default is never smuggled back in** (running only your own sources is a perfectly fine choice).
  It asks first, in a little dialog: "Empty the little warehouse? All subscriptions and your own DIY sources will be cleared, and there's no bringing them back.
  If you change your mind, the official default can always be restored with 'Restore default subscription' ~"
  After a reset, the Reset button greys out and Restore lights up, waiting for your decision.

## FAQ

**Why is there no live TV?**
On purpose. Live sources die the fastest; rather than keeping a section that opens to nothing,
we cut it and focused on on-demand. The curated channel list we once verified is archived in `docs/` in this repo —
if enough people ask for it, we will pick it back up.

**Why does some source find nothing / play nothing?**
All sources are third-party. Sites closing, moving or having a bad day is normal life — the app isn't broken.
Try: refresh your subscriptions, disable the dead source, or search the same title on another source.
The author updates the default subscription from time to time, but no source can be guaranteed alive at every moment. Sorry ~

**Double-clicked it and nothing happened?**
Most likely the WebView2 runtime is missing. Install "Microsoft Edge WebView2 Runtime" from Microsoft's site and try again.

**Does it secretly upload my data?**
No. There is no account system, no statistics and no telemetry. Your config, favorites and watch progress
live only in your local `%APPDATA%\LiteV` folder. The app only talks to the sources you enabled and the subscriptions you added.

**What about Mac / Android / iPhone?**
Windows only for now. Mac, Android and iOS are planned (the front end and core can be reused,
each platform just needs a thin shell), in the order Mac → Android → iOS, once the Windows build is stable.

**Does it keep running after I close the window?**
It does not. Single-process design: closing the window exits the app, releasing its process and port —
nothing is left in Task Manager. Feel free to close it once and check for yourself ~

## Support the author

The app itself is free and open source, made with love (and spare time). If it saved you some hunting-for-something-to-watch time,
you are welcome to buy the author a milk tea — every bit saved up turns into tokens for the AI assistant's fees (seriously).

<details>
<summary>👉 Click to reveal the donation QR codes</summary>

<table align="center">
<tr>
<td align="center"><img width="220" alt="WeChat Sponsor" src="https://github.com/user-attachments/assets/c81390d0-2710-4e74-8c7e-063888746999"><br>WeChat Sponsor</td>
<td align="center"><img width="220" alt="Alipay" src="https://github.com/user-attachments/assets/2dec6892-5961-44c5-992a-d66ec48df478"><br>Alipay</td>
</tr>
</table>

<p align="center">Screenshot a code, then pick it from your album in WeChat's "Scan" · Thank you for your support!</p>

</details>


No tip is perfectly fine too — a Star is already a huge encouragement.
Please report problems via GitHub Issues; a dead source can be reported there as well —
the author can usually fix it by editing `vod.json`, no new release needed.

## Disclaimer

1. **Nature of the project**: MeowWatch is an open-source video aggregation and playback tool,
   provided for learning and technical exchange only. The software itself does not store, produce,
   distribute or provide any video content; it merely aggregates and plays third-party public
   endpoints that the user adds.
2. **Content and copyright**: All content shown in the software comes from third-party data sources
   added by the user. Its legality and copyright rest with the corresponding data sources and
   rights holders, and are unrelated to this project. If any content infringes your lawful rights,
   please contact the corresponding data source; you may also notify us via GitHub Issues and we
   will assist after verification.
3. **User responsibility**: Users shall comply with the laws and regulations of their country/region
   and shall not use this software to infringe any third party's intellectual property rights or for
   any other unlawful purpose. Data and caches generated through use of this software should be
   cleared within 24 hours; any use beyond 24 hours requires authorization from the relevant
   rights holders. All consequences arising from the use of this software and third-party data
   sources rest with the user.
4. **No warranty**: This software is provided "as is". The author makes no warranties, express or
   implied, regarding its fitness, reliability or accuracy, and is not responsible for the
   availability, stability or content of third-party data sources. To the maximum extent permitted
   by law, the author shall not be liable for any direct, indirect, incidental, special or
   consequential damages arising from the use of this software.
5. **Data and privacy**: This software collects no user data and uses no statistics or telemetry
   components; configuration, favorites and watch history are stored only on the user's own device.

If you do not agree with any of the above, please stop using this software and delete it immediately.

## Credits

- Inspired by [LibreSpark/LibreTV](https://github.com/LibreSpark/LibreTV) — thank you.
  This project is an **independent, clean-room implementation** written from scratch;
  it uses none of LibreTV's source code, and the two projects' licenses do not constrain each other.
- [hls.js](https://github.com/video-dev/hls.js) (Apache-2.0) — all HLS playback runs on it.
- [go-webview2](https://github.com/jchv/go-webview2) (MIT) — lets the tiny exe open a real window.

## Build it yourself / Contributing

You don't need this section to use the app — the exe just works. It's for folks who like to tinker.

To build from source: you'll need Go 1.23+. Run `build.bat` in the project root
(or follow the commands in [BUILD.md](BUILD.md)), and you'll get the very same `喵看.exe`.

Curious how it's made, or want to contribute? The development notes live in
[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md) — issues and PRs are welcome ~

## License

[MIT](LICENSE)
