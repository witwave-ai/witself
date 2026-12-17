# Accept one shared inventory path case through the rendered verifier class,
# after the frozen delegation setup, at the fixed clock, tag and target.
# Homebrew's platform/install DSL is stubbed; no candidate or package manager
# is executed. Exit 0 prints accepted and exit 3 prints the closed refusal; a
# setup refusal or any other error is a failure, never an outcome.
class Formula
  def self.desc(*); end
  def self.homepage(*); end
  def self.license(*); end
  def self.depends_on(*); end
  def self.on_macos; end
  def self.on_linux; end
  def self.test; end
end
require "time"
abort "usage: platform_paths.rb formula root setup-document setup-envelope document envelope now tag os arch" unless ARGV.length == 10
formula, root, setup_document, setup_envelope, document, envelope, now, tag, os, arch = ARGV
load formula
verifier = Witself::ComponentSetVerifier.new([File.read(root)], now: Time.iso8601(now))
begin
  verifier.accept(setup_document, setup_envelope, "delegation")
rescue Witself::ComponentSetVerifier::Refusal => e
  warn "setup refused: #{e.message}"
  exit 4
end
begin
  accepted = verifier.accept(document, envelope, "component_set", expected_tag: tag, os: os, arch: arch)
rescue Witself::ComponentSetVerifier::Refusal => e
  puts e.message
  exit 3
end
raise "accepted_metadata_mutable" unless accepted.frozen? && accepted.values.all?(&:frozen?)
puts "accepted"
