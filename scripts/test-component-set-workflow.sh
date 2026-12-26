#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
ruby -E UTF-8:UTF-8 - <<'RUBY'
require 'yaml'

# Independent action pins. Also require each to be in use in the ordinary release.
CHECKOUT = 'actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1'
GO = 'actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e'
UPLOAD = 'actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9'
DOWNLOAD = 'actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333'
COSIGN = 'sigstore/cosign-installer@756fe2d284c7292c4e9b62c8a28f1e5629c59532'
SYFT = 'anchore/sbom-action/download-syft@66cbf4bc1f1c0d2edc94016e65bc221b6bb0ad6c'
ATTEST = 'actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8'
TEMP = '${{ runner.temp }}'
COMMIT = '${{ needs.guard.outputs.commit }}'
READ = {'contents'=>'read'}
TABLE = {
  'guard' => [[], READ.merge('actions'=>'read'), 10],
  'ordinary' => [%w[guard], READ, 15],
  'host' => [%w[guard ordinary], READ, 20],
  'postgresql' => [%w[guard], READ, 180],
  'pack' => [%w[guard ordinary host postgresql], READ, 30],
  'sign' => [%w[guard pack], READ.merge('id-token'=>'write', 'attestations'=>'write'), 15],
  'publish' => [%w[guard sign], {'contents'=>'write', 'actions'=>'read'}, 30]
}.freeze
ARGS = {
  'guard' => [],
  'ordinary' => %w[ordinary],
  'host' => %w[ordinary source host],
  'postgresql' => %w[pg-build postgresql],
  'pack' => %w[ordinary host postgresql pack records],
  'sign' => %w[pack sign],
  'publish' => %w[sign]
}.freeze
GUARD = 'bash scripts/component-set-release.sh rebuild-guard'
TESTS = %w[build-postgres16-linux component-set-release component-set-workflow].freeze

def download(name)
  {'uses'=>DOWNLOAD, 'with'=>{'name'=>name, 'path'=>"#{TEMP}/#{name}", 'digest-mismatch'=>'error'}}
end

def upload(name, path = "#{TEMP}/#{name}")
  {'uses'=>UPLOAD, 'with'=>{'name'=>name, 'path'=>path, 'overwrite'=>true,
    'if-no-files-found'=>'error', 'retention-days'=>30}}
end

def job(name, needs, permissions, minutes)
  steps = []
  result = {'runs-on'=>'ubuntu-24.04', 'permissions'=>permissions, 'timeout-minutes'=>minutes, 'steps'=>steps}
  result['needs'] = needs unless needs.empty?
  result['if'] = "github.ref_type == 'tag'" if name == 'publish'
  vars = {}
  vars['GH_TOKEN'] = '${{ github.token }}' if %w[guard ordinary publish].include?(name)
  vars['INPUT_TAG'] = '${{ inputs.tag }}' if name == 'guard'
  vars['TAG'] = '${{ needs.guard.outputs.tag }}' unless %w[guard postgresql].include?(name)
  vars['COMMIT'] = COMMIT if %w[ordinary host pack publish].include?(name)

  checkout = {'persist-credentials'=>false}
  if name == 'host'
    steps << {'uses'=>CHECKOUT, 'with'=>checkout.merge('path'=>'tools')}
    steps << {'uses'=>CHECKOUT, 'with'=>checkout.merge('path'=>'source', 'ref'=>COMMIT, 'fetch-depth'=>0)}
  else
    steps << {'uses'=>CHECKOUT, 'with'=>checkout}
  end
  if %w[host postgresql pack].include?(name)
    mod = name == 'host' ? 'source/go.mod' : 'go.mod'
    steps << {'uses'=>GO, 'with'=>{'go-version-file'=>mod, 'cache'=>false}}
  end
  steps << {'uses'=>COSIGN, 'with'=>{'cosign-release'=>'v3.1.2'}} if %w[ordinary sign].include?(name)
  steps << {'uses'=>SYFT} if name == 'pack'
  (needs - ['guard']).each do |input|
    vars["#{input.upcase}_SUMS"] = "${{ needs.#{input}.outputs.sums }}"
    steps << download(input)
  end

  prefix = name == 'host' ? 'tools/' : ''
  args = ARGS.fetch(name).map { |dir| dir == 'source' ? '"$GITHUB_WORKSPACE/source"' : %("$RUNNER_TEMP/#{dir}") }
  command = ["bash #{prefix}scripts/component-set-release.sh", name, *args].join(' ')
  verb = {'id'=>name, 'run'=>command}
  verb['env'] = vars unless vars.empty?
  steps << verb

  if name == 'guard'
    result['outputs'] = {'tag'=>'${{ steps.guard.outputs.tag }}', 'commit'=>'${{ steps.guard.outputs.commit }}'}
  elsif name != 'publish'
    result['outputs'] = {'sums'=>"${{ steps.#{name}.outputs.sums }}"}
    if name == 'postgresql'
      paths = "#{TEMP}/pg-build/logs/\n#{TEMP}/pg-build/artifacts/*.json\n"
      steps << upload('postgresql-diagnostics', paths).merge('if'=>'always()')
    elsif name == 'pack'
      steps << upload('records')
    elsif name == 'sign'
      paths = %w[component-set* witself-set-* postgresql-*].map { |glob| "#{TEMP}/sign/#{glob}\n" }.join
      steps << {'uses'=>ATTEST, 'with'=>{'subject-path'=>paths}}
    end
    steps << upload(name)
  end
  # The PostgreSQL build already owns the plain name for its own logs.
  log = name == 'postgresql' ? 'postgresql-script-diagnostics' : "#{name}-diagnostics"
  diagnostics = upload(log, "#{TEMP}/diagnostics")
  diagnostics['with']['if-no-files-found'] = 'ignore'
  steps << diagnostics.merge('if'=>'failure() || cancelled()')
  result
end

JOBS = TABLE.map { |name, row| [name, job(name, *row)] }.to_h
TRIGGER = {'workflow_dispatch'=>{'inputs'=>{'tag'=>{'type'=>'string', 'required'=>false,
  'description'=>'Existing stable release tag (required for a branch rehearsal)'}}}}
EXPECTED = {'name'=>'Component set', 'on'=>TRIGGER, 'permissions'=>{},
  'concurrency'=>{'group'=>'component-set-${{ inputs.tag || github.ref_name }}', 'cancel-in-progress'=>false},
  'jobs'=>JOBS}

def require_check(condition, reason)
  raise ArgumentError, reason unless condition
end

# Compare the entire job graph, including ordered steps. Identify the exact
# field for each failure, even when several actions share the same inputs.
def compare(actual, expected, path = [])
  return if actual == expected
  reason = path.join('.')
  case expected
  when Hash
    require_check(actual.is_a?(Hash) && actual.keys.sort == expected.keys.sort, "#{reason} keys")
    expected.each { |key, value| compare(actual[key], value, path + [key]) }
  when Array
    require_check(actual.is_a?(Array) && actual.length == expected.length, "#{reason} length")
    expected.each_with_index { |value, i| compare(actual[i], value, path + [i]) }
  else
    raise ArgumentError, reason
  end
end

def check(workflow, release, ci, make)
  require_check(!workflow.to_s.include?('secrets.'), 'secret reference')
  require_check(!workflow.to_s.include?('continue-on-error'), 'continue-on-error')
  workflow.fetch('jobs').each_value do |entry|
    entry.fetch('steps').each do |step|
      require_check(!step['run'].to_s.include?('${{'), 'expression in run')
    end
  end
  compare(workflow, EXPECTED)
  actions = release.values.flat_map { |entry| entry.fetch('steps', []).map { |s| s['uses'] } }
  [CHECKOUT, GO, UPLOAD, DOWNLOAD, COSIGN, SYFT, ATTEST].each do |action|
    require_check(actions.include?(action), "release pin #{action.split('@').first}")
  end
  steps = release.fetch('goreleaser').fetch('steps')
  index = steps.index { |s| s['name'] == 'Run GoReleaser' }
  require_check(index && index > 0 && steps[index-1]['run'] == GUARD &&
    steps.count { |s| s['run'] == GUARD } == 1, 'rebuild position and command')
  compare(steps[index-1], {'name'=>'Refuse to rebuild a release with component set files',
    'if'=>"github.event_name == 'push'", 'env'=>{'GH_TOKEN'=>'${{ secrets.GITHUB_TOKEN }}'}, 'run'=>GUARD}, ['rebuild'])

  recipe = make[/^check-infra:.*\n((?:\t.*\n)+)/, 1]
  TESTS.each do |test|
    command = "bash scripts/test-#{test}.sh"
    require_check(recipe && recipe.lines.count("\t#{command}\n") == 1, "check-infra #{test}")
    runs = ci.select { |s| s['run'] == command }
    require_check(runs.length == 1, "helm-full #{test}")
    step = runs.first.reject { |key, _| key == 'name' }
    compare(step, {'timeout-minutes'=>5, 'run'=>command}, [test])
  end
end

def read(name)
  File.read(name).gsub("\r\n", "\n")
end
def workflow(name)
  YAML.safe_load(read(".github/workflows/#{name}.yml"))
end
component = workflow('component-set')
component['on'] = component.delete(true) if component.key?(true)
release = workflow('release').fetch('jobs')
ci = workflow('ci').fetch('jobs').fetch('helm-full').fetch('steps')
make = read('Makefile')
args = [component, release, ci, make]
check(*args)
require_check(!read('.github/workflows/component-set.yml').include?('secrets.'), 'raw secret reference')

# Mutate copies, one pin at a time, and require the intended assertion.
def broken(reason)
  yield
  abort "accepted change to #{reason}"
rescue ArgumentError => e
  abort "#{reason} failed at #{e.message}" unless e.message == reason
  @count = (@count || 0) + 1
end
def copy(value)
  Marshal.load(Marshal.dump(value))
end
def each_field(value, path = [], &block)
  case value
  when Hash
    value.each { |key, item| each_field(item, path + [key], &block) }
  when Array
    value.each_with_index { |item, i| each_field(item, path + [i], &block) }
  else
    yield path
  end
end
each_field(component) do |path|
  other = copy(component)
  parent = path.length == 1 ? other : other.dig(*path[0...-1])
  parent[path.last] = 'changed'
  broken(path.join('.')) { check(other, release, ci, make) }
end
{
  'permissions keys'=>proc { |w| w['permissions']['contents'] = 'write' },
  'on keys'=>proc { |w| w['on']['push'] = {} },
  'jobs keys'=>proc { |w| w['jobs'].delete('pack') },
  'jobs.sign keys'=>proc { |w| w['jobs']['sign']['if'] = 'always()' },
  'jobs.host.steps length'=>proc { |w| w['jobs']['host']['steps'].shift },
  'jobs.sign.steps length'=>proc { |w| w['jobs']['sign']['steps'] << {'run'=>'another'} },
  'expression in run'=>proc { |w| w['jobs']['guard']['steps'][1]['run'] = 'echo ${{ inputs.tag }}' },
  'secret reference'=>proc { |w| w['jobs']['guard']['steps'][1]['env']['GH_TOKEN'] = '${{ secrets.X }}' },
  'continue-on-error'=>proc { |w| w['jobs']['pack']['continue-on-error'] = true }
}.each do |reason, edit|
  other = copy(component)
  edit.call(other)
  broken(reason) { check(other, release, ci, make) }
end
# Every job keeps its log after a failure and after a cancellation.
TABLE.each_key do |name|
  other = copy(component)
  steps = other['jobs'][name]['steps']
  last = "jobs.#{name}.steps.#{steps.length - 1}"
  steps.last['if'] = 'failure()'
  broken("#{last}.if") { check(other, release, ci, make) }
  steps.last.delete('if')
  broken("#{last} keys") { check(other, release, ci, make) }
  steps.pop
  broken("jobs.#{name}.steps length") { check(other, release, ci, make) }
end
# Two uploads of one name would replace each other within a run.
names = component['jobs'].values.flat_map { |entry| entry['steps'] }
  .select { |s| s['uses'] == UPLOAD }.map { |s| s['with']['name'] }
require_check(names.uniq.length == names.length, 'repeated artifact name')
['if', 'env', 'run', 'position'].each do |field|
  other = copy(release)
  steps = other['goreleaser']['steps']
  index = steps.index { |s| s['run'] == GUARD }
  reason = 'rebuild position and command'
  case field
  when 'if' then steps[index]['if'] = 'always()'; reason = 'rebuild.if'
  when 'env' then steps[index]['env']['GH_TOKEN'] = 'other'; reason = 'rebuild.env.GH_TOKEN'
  when 'run' then steps[index]['run'] += ' extra'
  when 'position' then steps.insert(index + 1, {'run'=>'echo gap'})
  end
  broken(reason) { check(component, other, ci, make) }
end
TESTS.each do |test|
  command = "bash scripts/test-#{test}.sh"
  broken("check-infra #{test}") { check(component, release, ci, make.sub("\t#{command}\n", '')) }
  other = copy(ci)
  step = other.find { |s| s['run'] == command }
  step['timeout-minutes'] = 6
  broken("#{test}.timeout-minutes") { check(component, release, other, make) }
  other.delete(step)
  broken("helm-full #{test}") { check(component, release, other, make) }
end
puts "component set workflow checks passed (#{@count} rejected changes)"
RUBY
