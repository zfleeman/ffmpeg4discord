# The Homebrew formula. packaging/build.sh fills in the blanks and saves the result to dist/ff4d.rb.
class Ff4d < Formula
  desc "Compress a video to fit under a file size, for Discord and other chat apps"
  homepage "https://github.com/zfleeman/ffmpeg4discord"
  version "{{version}}"
  license "GPL-3.0-or-later"

  depends_on "ffmpeg"

  on_macos do
    on_arm do
      url "https://github.com/zfleeman/ffmpeg4discord/releases/download/v{{version}}/ff4d-darwin-arm64.tar.gz"
      sha256 "{{sha256 ff4d-darwin-arm64.tar.gz}}"
    end
    on_intel do
      url "https://github.com/zfleeman/ffmpeg4discord/releases/download/v{{version}}/ff4d-darwin-amd64.tar.gz"
      sha256 "{{sha256 ff4d-darwin-amd64.tar.gz}}"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/zfleeman/ffmpeg4discord/releases/download/v{{version}}/ff4d-linux-arm64.tar.gz"
      sha256 "{{sha256 ff4d-linux-arm64.tar.gz}}"
    end
    on_intel do
      url "https://github.com/zfleeman/ffmpeg4discord/releases/download/v{{version}}/ff4d-linux-amd64.tar.gz"
      sha256 "{{sha256 ff4d-linux-amd64.tar.gz}}"
    end
  end

  def install
    bin.install "ff4d"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/ff4d --version")
  end
end
