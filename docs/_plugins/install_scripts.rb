# frozen_string_literal: true

# Serves the repository's install scripts at takt.now/install and
# takt.now/install.ps1, byte for byte, so `curl -fsSL https://takt.now/install | sh`
# and `irm https://takt.now/install.ps1 | iex` always run what is in this
# checkout. The install guide lives at /installing/.
module TaktInstallScripts
  SCRIPTS = { "install" => "install.sh", "install.ps1" => "install.ps1" }.freeze

  class Script < Jekyll::StaticFile
    def initialize(site, url, source)
      super(site, File.dirname(source), "", File.basename(source))
      @url = url
      @source = source
    end

    def path = @source
    def destination(dest) = File.join(dest, @url)
  end

  class Generator < Jekyll::Generator
    safe true
    priority :lowest

    def generate(site)
      root = File.expand_path("..", site.source)
      SCRIPTS.each do |url, file|
        source = File.join(root, file)
        raise "install script #{source} is missing" unless File.file?(source)
        site.static_files << Script.new(site, url, source)
      end
    end
  end
end
