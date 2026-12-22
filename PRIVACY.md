# Privacy

`ff4d` compresses videos on your own computer. It doesn't upload your videos, collect any information about you, or have accounts or tracking.

It uses the internet for two things:

- **Checking for updates.** When you run it on a video, `ff4d` asks GitHub for the number of its latest release.
- **Styling the web UI.** The web UI runs on your computer, but the page loads its styles, icons, and buttons (Bootstrap) from a public service called jsDelivr.

Neither request includes anything about you or your videos. Like any website you visit, GitHub and jsDelivr can see your IP address. See [GitHub's privacy statement](https://docs.github.com/en/site-policy/privacy-policies/github-general-privacy-statement) and [jsDelivr's privacy policy](https://www.jsdelivr.com/terms/privacy-policy).

The Windows installer also uses the internet, to download `ff4d` from GitHub and FFmpeg through winget.

Questions? [Open an issue](https://github.com/zfleeman/ffmpeg4discord/issues).
