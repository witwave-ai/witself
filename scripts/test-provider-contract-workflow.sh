#!/usr/bin/env bash
set -euo pipefail

source_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
python3 - "$source_root" <<'PY'
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def job(text, name):
    match = re.search(r"^  " + re.escape(name) + r":\n(.*?)(?=^  [a-z][\w-]*:|\Z)", text, re.M | re.S)
    require(match is not None, "missing job " + name)
    return match[1]


def step(text, name):
    match = re.search(r"^      - name: " + re.escape(name) + r"\n(.*?)(?=^      - |\Z)", text, re.M | re.S)
    require(match is not None, "missing step " + name)
    return match[1]


def check_native_proof(text):
    native = job(text, "provider-integration-contract")
    normal_name = "Component-set bootstrap parity and remote-only archive boundary"
    proof_name = "Native private generation owner proof"
    upload_name = "Upload native private generation proof receipt"
    normal = step(native, normal_name)
    proof = step(native, proof_name)
    upload = step(native, upload_name)
    names = re.findall(r"^      - name: (.+)$", native, re.M)
    require(names.count(proof_name) == 1 and names.count(upload_name) == 1,
            "one native proof and receipt upload")
    require(names.index(proof_name) == names.index(normal_name) + 1 and
            names.index(upload_name) == names.index(proof_name) + 1,
            "proof immediately follows whole trust and retains receipt")
    require("run: go test ./internal/localcell/trust/... -count=1" in normal,
            "whole trust remains unfiltered")
    require(re.findall(r"^        if: (.+)$", proof, re.M) == ["runner.os == 'Windows'"],
            "native proof Windows only and enabled")
    require("id: trust_native_proof" in proof and "shell: pwsh" in proof and
            "timeout-minutes: 40" in proof,
            "native proof identity shell and bound")
    command = ('go run ./tools/trust-native-proof --output (Join-Path $env:RUNNER_TEMP '
               '"trust-native-proof-$env:GITHUB_RUN_ID-$env:GITHUB_RUN_ATTEMPT.json")')
    require(command in proof and "exit $LASTEXITCODE" in proof,
            "native proof command and failure propagation")
    require(not re.search(r"^\s+continue-on-error:", proof + upload, re.M),
            "native proof and receipt cannot ignore failures")
    require(re.findall(r"^        if: (.+)$", upload, re.M) ==
            ["${{ always() && runner.os == 'Windows' && steps.trust_native_proof.outcome != 'skipped' }}"],
            "retain receipt after attempted Windows proof including failure")
    pinned = re.findall(r"uses: (actions/upload-artifact@[^\s]+)",
                        step(native, "Upload sanitized provider cell"))
    require(re.findall(r"uses: (actions/upload-artifact@[^\s]+)", upload) == pinned and len(pinned) == 1,
            "native receipt uses existing upload pin")
    require(re.findall(r"^\s+name: (.+)$", upload, re.M) ==
            ["trust-native-proof-${{ github.run_id }}-${{ github.run_attempt }}"],
            "native receipt separate from cell aggregation")
    require(re.findall(r"^\s+path: (.+)$", upload, re.M) ==
            ["${{ runner.temp }}/trust-native-proof-${{ github.run_id }}-${{ github.run_attempt }}.json"],
            "upload only sanitized receipt")
    require("if-no-files-found: error" in upload, "absent attempted receipt fails")


def native_proof_fixtures(source):
    native = job(source, "provider-integration-contract")
    proof = step(native, "Native private generation owner proof")
    upload = step(native, "Upload native private generation proof receipt")
    fixtures = [
        (proof, ""),
        (proof, proof.replace("runner.os == 'Windows'", "runner.os == 'Linux'")),
        (proof, proof.replace("runner.os == 'Windows'", "false")),
        (proof, proof.replace("shell: pwsh", "continue-on-error: true\n        shell: pwsh")),
        (proof, proof.replace("exit $LASTEXITCODE", "exit 0")),
        (upload, ""),
        (upload, upload.replace("always() &&", "success() &&")),
        (upload, upload.replace("outcome != 'skipped'", "outcome == 'success'")),
        (upload, upload.replace("trust-native-proof-${{ github.run_id }}", "provider-contract-cell-${{ github.run_id }}")),
        (upload, upload.replace(".json", "*")),
        (upload, upload.replace("if-no-files-found: error", "if-no-files-found: ignore")),
        (upload, upload.replace("uses: actions/upload-artifact@", "uses: actions/download-artifact@")),
        (upload, upload.replace("with:", "continue-on-error: true\n        with:")),
    ]
    # CI's combined macOS job copies both steps, so edit them in their source job.
    require(source.count(native) == 1, "unique native proof fixture job")
    for old, replacement in fixtures:
        require(native.count(old) == 1, "unique native proof fixture anchor")
        mutated = source.replace(native, native.replace(old, replacement, 1), 1)
        for variant in (mutated, mutated.replace("\n", "\r\n")):
            try:
                check(variant, "ci")
            except AssertionError:
                continue
            raise AssertionError("native proof negative fixture survived")
    return len(fixtures) * 2


def check_macos_arm64(text, aggregate):
    combined = job(text, "macos-arm64-native")
    require("    strategy:\n      fail-fast: false\n      matrix:\n        include:\n"
            "          - platform: macos-arm64\n            target: macos-arm64\n            runner: macos-15\n"
            "    runs-on: ${{ matrix.runner }}\n" in combined, "exact macOS arm64 native matrix")
    every, macos = "Require every native provider job", "Require the macOS arm64 provider job"
    result = step(aggregate, macos)
    require([line.strip() for line in result.splitlines() if line.strip()] == [
                "env:", "MACOS_ARM64_RESULT: ${{ needs.macos-arm64-native.result }}",
                'run: test "$MACOS_ARM64_RESULT" = success',
            ], "macOS arm64 failure cannot be hidden")
    require(re.findall(r"^      - (.+)$", aggregate, re.M)[:2] == ["name: " + every, "name: " + macos],
            "both native results are required before any evidence is read")


def check(text, workflow):
    text = text.replace("\r\n", "\n")
    if workflow == "ci":
        check_native_proof(text)
    native_id = "provider-integration-contract" if workflow == "ci" else "provider-integration-verify"
    native = job(text, native_id)
    aggregate = job(text, "provider-contract-evidence")
    require("fail-fast: false" in native, "all native outcomes run")
    rows = [
        ("linux-x64", "ubuntu-24.04"), ("linux-arm64", "ubuntu-24.04-arm"),
        ("macos-intel", "macos-15-intel"), ("macos-arm64", "macos-15"),
        ("windows-x64", "windows-latest")]
    if workflow == "ci":
        # CI runs this cell in macos-arm64-native, checked below.
        rows.remove(("macos-arm64", "macos-15"))
    require(re.findall(r"- target: ([\w-]+)\n\s+runner: ([\w.-]+)", native) == rows, "exact native matrix")
    for name in ("Universal installer artifact smoke", "Windows binary installer smoke",
                 "PowerShell static analysis", "Native platform safety primitives",
                 "Managed instruction platform primitives", "Codex Windows hook contract"):
        step(native, name)
    signup = step(native, "Native signup journal and recovery")
    signup_selector = (
        "^(TestWindowsAccountProvisionJournalSyncBoundary|TestAccountProvisionJournalLifecycle|"
        "TestAccountProvisionBeginResyncsAmbiguousPromotionBeforeReturningCandidate|"
        "TestAccountCreateResumesAmbiguousProvisionWithSameID|"
        "TestAccountCreateSuccessfulSuccessorSavesCredentialAndRecoversOffline|"
        "TestAccountCreatePendingReconsentRequiresDurabilityBeforeRemoteRegistration|"
        "TestAccountProvisionWindowsPrivateCreationBeforeWrite|"
        "TestAccountProvisionWindowsPrivateDescriptorPolicy|"
        "TestAccountProvisionWindowsPrivateHandleRejectsUnsafeACLWithoutRepair|"
        "TestAccountProvisionWindowsPrivateCreationPreservesExistingObjects|"
        "TestAccountProvisionWindowsPrivateHandleIdentityFences|"
        "TestAccountProvisionWindowsPrivateHandleRejectsReparsePath|"
        "TestWindowsAccountProvisionMissingParentRefusesWithoutMutation|"
        "TestWindowsAccountProvisionReparseParentRefusesWithoutMutation|"
        "TestWindowsAccountProvisionUnsafeExistingHomeIsNotRepaired|"
        "TestWindowsAccountProvisionFixedAnchorDurabilityReplay|"
        "TestWindowsAccountProvisionExistingLockReestablishesPublication|"
        "TestWindowsAccountProvisionTemporaryDeletionBindsIdentity|"
        "TestWindowsAccountProvisionRetainedAncestorsBlockReplacement|"
        "TestWindowsAccountProvisionAvailabilityRejectsUnsafeConfigWithoutRepair|"
        "TestWindowsAccountProvisionTemporaryCreationIsPrivateBeforeWrite)$"
    )
    require(native.count("- name: Native signup journal and recovery") == 1 and
            [line.strip() for line in signup.splitlines() if line.strip()] == [
                "if: runner.os == 'Windows'", "run: >-",
                "go test -json ./internal/local ./cmd/witself",
                "-run '" + signup_selector + "'", "-count=1",
            ], "exact blocking Windows signup journal and recovery tests")
    build = step(native, "Build native Witself client")
    require("shell: bash" in build and
            'if [[ "$RUNNER_OS" == Windows ]]; then executable_suffix=".exe"; fi' in build and
            'go build -o "$RUNNER_TEMP/witself-native-smoke$executable_suffix" ./cmd/witself' in build,
            "preliminary native build must leave the checkout clean on Windows")
    runner = step(native, "Run provider contracts and retain sanitized outcomes")
    require("shell: bash" in runner, "portable runner shell")
    require('"$reporter" run' in runner and 'go build -o "$reporter" ./tools/provider-contract-evidence' in runner,
            "fixed tool owns test execution and exit")
    require('if [[ "$RUNNER_OS" == Windows ]]; then executable_suffix=".exe"; fi' in runner,
            "Windows preserved installer output")
    require('--binary "$RUNNER_TEMP/witself-installed$executable_suffix" --dist dist' in runner,
            "actual installer archive input")
    require('PROVIDER_TARGET: ${{ matrix.target }}' in runner, "target passed through environment")
    upload = step(native, "Upload sanitized provider cell")
    require("if: always()" in upload, "failed cell retained")
    require("name: provider-contract-cell-${{ matrix.target }}-${{ github.run_id }}-${{ github.run_attempt }}" in upload,
            "cell attempt identity")
    require(re.findall(r"^\s+path: (.+)$", upload, re.M) ==
            ["${{ runner.temp }}/provider-contract-${{ matrix.target }}.json"], "only sanitized cell uploaded")
    if workflow == "ci":
        require(re.findall(r"^    needs: (.+)$", native, re.M) == ["changes"] and
                re.findall(r"^    if: (.+)$", native, re.M) == ["needs.changes.outputs.application == 'true'"],
                "native provider jobs use only the positive application scope")
        require(re.findall(r"^    needs: (.+)$", aggregate, re.M) == [f"[changes, {native_id}, macos-arm64-native]"] and
                re.findall(r"^    if: (.+)$", aggregate, re.M) == ["always() && needs.changes.outputs.application == 'true'"],
                "application aggregate observes every native outcome")
        check_macos_arm64(text, aggregate)
    else:
        require(f"needs: [{native_id}]" in aggregate and "if: always()" in aggregate,
                "aggregate observes every native outcome")
    result = step(aggregate, "Require every native provider job")
    require(f"NATIVE_RESULT: ${{{{ needs.{native_id}.result }}}}" in result and
            'run: test "$NATIVE_RESULT" = success' in result, "native failure cannot be hidden")
    download = step(aggregate, "Download this attempt's provider cells")
    require("pattern: provider-contract-cell-*-${{ github.run_id }}-${{ github.run_attempt }}" in download,
            "current attempt download")
    require("merge-multiple: false" in download and "digest-mismatch: error" in download,
            "no overwrite or digest fallback")
    require(not re.search(r"^\s+(?:github-token|run-id|repository):", download, re.M),
            "current workflow scoped download")
    validation = step(aggregate, "Validate complete provider matrix")
    require('go run ./tools/provider-contract-evidence aggregate' in validation,
            "strict aggregate tool")
    require('--input-dir "$RUNNER_TEMP/provider-contract-cells"' in validation,
            "separate downloaded cell directories")
    for command in (runner, validation):
        for argument in ('--expected-commit "$GITHUB_SHA"', '--repository "$GITHUB_REPOSITORY"',
                         '--run-id "$GITHUB_RUN_ID" --run-attempt "$GITHUB_RUN_ATTEMPT"',
                         '--source-ref "$GITHUB_REF" --release-tag "$release_tag"',
                         '--workflow ' + workflow):
            require(argument in command, "trusted identity argument " + argument)
        require('release_tag=""' in command, "no invented release tag")
        if workflow == "release":
            require('if [[ "$GITHUB_EVENT_NAME" == push ]]; then release_tag="$GITHUB_REF_NAME"; fi' in command,
                    "manual dispatch is not publishing")
        # Interpolation belongs in env, never directly in an executed script.
        script = command.split("run: |", 1)[1]
        require("${{" not in script and "|| true" not in script and "continue-on-error" not in command,
                "no direct context interpolation or ignored failure")
    aggregate_upload = step(aggregate, "Upload validated provider matrix")
    require("name: provider-contract-matrix-${{ github.run_id }}-${{ github.run_attempt }}" in aggregate_upload,
            "aggregate attempt identity")
    require(re.findall(r"^\s+path: (.+)$", aggregate_upload, re.M) ==
            ["${{ runner.temp }}/provider-contract-evidence.json"], "only aggregate JSON uploaded")
    for upload_step in (upload, aggregate_upload):
        require("retention-days: 90" in upload_step and "if-no-files-found: error" in upload_step,
                "retained evidence required")
    for block in (native, aggregate):
        require("secrets." not in block and "continue-on-error" not in block, "credential-free mandatory contracts")
        require(all(re.match(r"[\w/-]+@[0-9a-f]{40}(?:\s+#.*)?$", use)
                    for use in re.findall(r"^\s*-?\s*uses: (.+)$", block, re.M)), "immutable action pins")
    if workflow == "ci":
        gate = job(text, "go")
        require(re.findall(r"^    needs: (.+)$", gate, re.M) == [
                    "[changes, website, docs, apple, go-rest, go-rest-localcell, go-store, go-capture-principals, go-standalone-restart, go-capture-mixed, go-infra, localcell-windows, localcell-windows-native, client-windows, localcell-unix, macos-arm64-native, postgres-backup-image, postgres-image-mirror, provider-contract-evidence, static-analysis]"] and
                re.findall(r"^    if: (.+)$", gate, re.M) == ["${{ always() }}"] and
                "NEEDS_JSON: ${{ toJSON(needs) }}" in gate and
                "run: node scripts/ci-product-gate.mjs" in gate,
                "required go check enforces aggregate")
    else:
        publish = job(text, "goreleaser")
        require("provider-integration-verify, provider-contract-evidence," in publish,
                "publication requires aggregate")
        download = step(publish, "Download validated provider release evidence")
        require("name: provider-contract-matrix-${{ github.run_id }}-${{ github.run_attempt }}" in download
                and "digest-mismatch: error" in download, "exact publication aggregate")
        staging = step(publish, "Stage exact tagged provider evidence before signing")
        require("if: github.event_name == 'push'" in staging and "validate-release" in staging,
                "tag evidence revalidated before signing")
        for argument in ('--input "$report" --version "${GITHUB_REF_NAME#v}" --commit "$GITHUB_SHA"',
                         '--repository "$GITHUB_REPOSITORY"',
                         '--run-id "$GITHUB_RUN_ID" --run-attempt "$GITHUB_RUN_ATTEMPT"'):
            require(argument in staging, "trusted publication identity")
        require('cp "$report" evidence/provider-contract-release/provider-contract-evidence.json' in staging,
                "fixed ignored staging path")
        require(publish.index("name: Stage exact tagged") < publish.index("name: Run GoReleaser") <
                publish.index("name: Preserve signed provider evidence") <
                publish.index("name: Verify signed release artifact contract"), "publication order")
        preserve = step(publish, "Preserve signed provider evidence in local artifact set")
        require("if: github.event_name == 'push'" in preserve and
                "cmp evidence/provider-contract-release/provider-contract-evidence.json dist/provider-contract-evidence.json" in preserve,
                "unchanged signed bytes reach verifier")


try:
    canaries = [
        ("matrix omission", "- target: linux-arm64", "- target: unsupported"),
        ("floating linux runner", "runner: ubuntu-24.04\n", "runner: ubuntu-latest\n"),
        ("missing neighbor", "name: Codex Windows hook contract", "name: Removed hook gate"),
        ("missing signup recovery step", "name: Native signup journal and recovery", "name: Removed signup gate"),
        ("missing native directory sync probe", "TestWindowsAccountProvisionJournalSyncBoundary|", ""),
        ("missing private Windows coverage", "|TestAccountProvisionWindowsPrivateCreationBeforeWrite", ""),
        ("missing runtime Windows coverage", "|TestWindowsAccountProvisionMissingParentRefusesWithoutMutation", ""),
        ("missing native signup JSON", "go test -json ./internal/local ./cmd/witself", "go test ./internal/local ./cmd/witself"),
        ("checkout build output", 'go build -o "$RUNNER_TEMP/witself-native-smoke$executable_suffix" ./cmd/witself',
         'go build ./cmd/witself'),
        ("wrong archive input", '--dist dist', '--dist unrelated'),
        ("lost exit", '"$reporter" run', '"$reporter" obsolete'),
        ("failed upload skipped", "if: always()", "if: success()"),
        ("broad upload", "path: ${{ runner.temp }}/provider-contract-${{ matrix.target }}.json", "path: ./"),
        ("stale attempt", "--run-attempt \"$GITHUB_RUN_ATTEMPT\"", '--run-attempt 1'),
        ("stale downloads", "pattern: provider-contract-cell-*-${{ github.run_id }}-${{ github.run_attempt }}", "pattern: provider-contract-cell-*"),
        ("overwrite cells", "merge-multiple: false", "merge-multiple: true"),
        ("digest mismatch ignored", "digest-mismatch: error", "digest-mismatch: warn"),
        ("native gate bypass", 'run: test "$NATIVE_RESULT" = success', 'run: echo success'),
        ("short retention", "retention-days: 90", "retention-days: 1"),
    ]
    count = 0
    for workflow in ("ci", "release"):
        source = (root / ".github/workflows" / (workflow + ".yml")).read_text()
        check(source, workflow)
        check(source.replace("\n", "\r\n"), workflow)
        if workflow == "ci":
            count += native_proof_fixtures(source)
        for name, before, after in canaries:
            # Target the native/evidence jobs so older unrelated steps cannot
            # satisfy the fixture mutation accidentally.
            begin = source.index("  provider-integration-")
            prefix, suffix = source[:begin], source[begin:]
            require(before in suffix, "canary has a target: " + name)
            try:
                check(prefix + suffix.replace(before, after, 1), workflow)
            except AssertionError:
                count += 1
                continue
            raise AssertionError("accepted canary " + workflow + ": " + name)
        if workflow == "ci":
            scope_canaries = [
                ("native scope bypass", "    if: needs.changes.outputs.application == 'true'", "    if: always()"),
                ("aggregate outcome bypass", "    if: always() && needs.changes.outputs.application == 'true'", "    if: success() && needs.changes.outputs.application == 'true'"),
                ("aggregate lost scope dependency", "    needs: [changes, provider-integration-contract, macos-arm64-native]", "    needs: [provider-integration-contract, macos-arm64-native]"),
            ]
            begin = source.index("  provider-integration-")
            prefix, suffix = source[:begin], source[begin:]
            for name, before, after in scope_canaries:
                require(before in suffix, "scope canary has a target: " + name)
                try:
                    check(prefix + suffix.replace(before, after, 1), workflow)
                except AssertionError:
                    count += 1
                    continue
                raise AssertionError("accepted scope canary: " + name)
            # The combined macOS job. Each canary names its job, so that a copied
            # step cannot be the target, and the reason that must reject it.
            evidence, combined = "provider-contract-evidence", "macos-arm64-native"
            hidden = "macOS arm64 failure cannot be hidden"
            required = 'run: test "$MACOS_ARM64_RESULT" = success'
            requirement = "      - name: Require the macOS arm64 provider job\n" + step(
                job(source, evidence), "Require the macOS arm64 provider job")
            job_canaries = [
                ("aggregate lost macOS arm64 dependency", evidence, ", macos-arm64-native]", "]",
                 "application aggregate observes every native outcome"),
                ("go lost macOS arm64 dependency", "go", " macos-arm64-native,", "", "required go check enforces aggregate"),
                ("macOS arm64 requirement removed", evidence, requirement, "",
                 "missing step Require the macOS arm64 provider job"),
                ("macOS arm64 requirement accepts a skip", evidence, required,
                 'run: test "$MACOS_ARM64_RESULT" != failure', hidden),
                ("macOS arm64 requirement skipped", evidence, required, "if: false\n        " + required, hidden),
                ("macOS arm64 requirement ignores its failure", evidence, required,
                 "continue-on-error: true\n        " + required, hidden),
                ("macOS arm64 requirement reads another job", evidence, "needs.macos-arm64-native.result",
                 "needs.provider-integration-contract.result", hidden),
                ("another step runs before the macOS arm64 requirement", evidence, requirement,
                 "      - uses: ./early\n" + requirement, "both native results are required before any evidence is read"),
                ("macOS arm64 cell on the Intel runner", combined, "runner: macos-15\n", "runner: macos-15-intel\n",
                 "exact macOS arm64 native matrix"),
                ("macOS arm64 cell under another target", combined, "target: macos-arm64\n", "target: macos-intel\n",
                 "exact macOS arm64 native matrix"),
                ("second row in the macOS arm64 job", combined, "            runner: macos-15\n",
                 "            runner: macos-15\n          - platform: macos-intel\n            target: macos-intel\n"
                 "            runner: macos-15-intel\n", "exact macOS arm64 native matrix"),
                ("macOS arm64 row back in the provider job", "provider-integration-contract",
                 "            runner: macos-15-intel\n", "            runner: macos-15-intel\n"
                 "          - target: macos-arm64\n            runner: macos-15\n", "exact native matrix"),
            ]
            for name, job_id, before, after, reason in job_canaries:
                section = job(source, job_id)
                require(source.count(section) == 1 and section.count(before) == 1 and before != after,
                        "job canary has one target: " + name)
                try:
                    check(source.replace(section, section.replace(before, after, 1), 1), workflow)
                except AssertionError as error:
                    require(str(error) == reason, f"job canary {name} rejected for another reason: {error}")
                    count += 1
                    continue
                raise AssertionError("accepted job canary: " + name)
    config = (root / ".goreleaser.yaml").read_text()
    conditional = "glob: '{{ if not .IsSnapshot }}evidence/provider-contract-release/provider-contract-evidence.json{{ end }}'"
    for section in ("checksum", "release"):
        block = re.search(r"^" + section + r":\n(.*?)(?=^[a-z][\w_]*:|\Z)", config, re.M | re.S)
        require(block is not None and block[1].count(conditional) == 1 and
                "name_template: provider-contract-evidence.json" in block[1],
                "tag-only evidence in " + section)
    for gate in (root / "Makefile", root / ".github/workflows/ci.yml", root / ".github/workflows/release.yml"):
        require("bash scripts/test-provider-contract-workflow.sh" in gate.read_text(),
                "regression gate wired into " + gate.name)
except (AssertionError, OSError) as error:
    print("provider contract workflow: FAIL: " + str(error), file=sys.stderr)
    sys.exit(1)
print(f"provider contract workflow: PASS (both workflows and {count} rejection canaries)")
PY
