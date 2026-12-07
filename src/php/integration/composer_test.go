package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/cloudfoundry/switchblade"
	"github.com/sclevine/spec"
	"gopkg.in/yaml.v2"

	. "github.com/cloudfoundry/switchblade/matchers"
	. "github.com/onsi/gomega"
)

func testComposer(platform switchblade.Platform, fixtures string) func(*testing.T, spec.G, spec.S) {
	return func(t *testing.T, context spec.G, it spec.S) {
		var (
			Expect     = NewWithT(t).Expect
			Eventually = NewWithT(t).Eventually

			name string
		)

		it.Before(func() {
			var err error
			name, err = switchblade.RandomName()
			Expect(err).NotTo(HaveOccurred())
		})

		it.After(func() {
			if t.Failed() && name != "" {
				t.Logf("❌ FAILED TEST - App/Container: %s", name)
				t.Logf("   Platform: %s", settings.Platform)
			}
			if name != "" && (!settings.KeepFailedContainers || !t.Failed()) {
				Expect(platform.Delete.Execute(name)).To(Succeed())
			}
		})

		context("default PHP composer app", func() {
			it("builds and runs the app", func() {
				deployment, logs, err := platform.Deploy.
					WithEnv(map[string]string{
						"COMPOSER_GITHUB_OAUTH_TOKEN": os.Getenv("COMPOSER_GITHUB_OAUTH_TOKEN"),
					}).
					Execute(name, filepath.Join(fixtures, "composer_default"))
				Expect(err).NotTo(HaveOccurred())

				Eventually(logs).Should(SatisfyAll(
					ContainSubstring("Installing Composer dependencies"),
				))

				if !settings.Cached {
					Eventually(logs).Should(
						ContainSubstring("-----> Using custom GitHub OAuth token in $COMPOSER_GITHUB_OAUTH_TOKEN"),
					)
				}

				Eventually(deployment).Should(Serve(
					ContainSubstring("<p style='text-align: center'>Powered By Cloud Foundry Buildpacks</p>"),
				))
			})
		})

		context("Composer app with custom path", func() {
			it("builds and runs the app", func() {
				_, logs, err := platform.Deploy.
					WithEnv(map[string]string{
						"COMPOSER_PATH":               "meatball/sub",
						"COMPOSER_GITHUB_OAUTH_TOKEN": os.Getenv("COMPOSER_GITHUB_OAUTH_TOKEN"),
					}).
					Execute(name, filepath.Join(fixtures, "composer_custom_path"))
				Expect(err).NotTo(HaveOccurred())

				Eventually(logs).Should(SatisfyAll(
					ContainSubstring("Installing Composer dependencies"),
				))
			})
		})

		context("composer app with non-existent dependency", func() {
			it("fails with error", func() {
				_, logs, err := platform.Deploy.
					WithEnv(map[string]string{
						"COMPOSER_GITHUB_OAUTH_TOKEN": os.Getenv("COMPOSER_GITHUB_OAUTH_TOKEN"),
					}).
					Execute(name, filepath.Join(fixtures, "composer_invalid_dependency"))
				Expect(err).To(HaveOccurred())
				Expect(err).To(MatchError(ContainSubstring("App staging failed")))

				Eventually(logs).Should(
					ContainSubstring("-----> Composer command failed"),
				)
			})
		})

		// Regression test for https://github.com/cloudfoundry/php-buildpack/issues/1220
		// In v5, pickPHPVersion incorrectly re-evaluated package-level PHP constraints from
		// composer.lock (e.g. an upper bound written before a newer PHP line existed) and
		// fell back to the default PHP version even when composer.json explicitly required
		// a newer line. The fix restores v4 semantics: only the top-level require.php in
		// composer.json is used for version selection.
		//
		// The fixture is generated from manifest.yml so it tracks the PHP lines the
		// buildpack actually ships instead of pinning versions that go stale.
		context("composer.json requires a non-default PHP line while composer.lock has stale package constraints", func() {
			it("selects the composer.json line, ignoring stale package constraints in composer.lock (issue #1220)", func() {
				defaultLine, lines, err := phpReleaseLinesFromManifest(fixtures)
				Expect(err).NotTo(HaveOccurred())

				// Pick any line other than the default. The stale constraint below
				// excludes the target line but includes the default, so the buggy
				// behaviour would fall back to the default PHP version.
				targetLine := lines[len(lines)-1]
				if targetLine == defaultLine {
					targetLine = lines[0]
				}
				staleConstraint := ">" + targetLine
				if versionLineLess(defaultLine, targetLine) {
					staleConstraint = "<" + targetLine
				}

				appDir := t.TempDir()
				Expect(os.MkdirAll(filepath.Join(appDir, "htdocs"), 0755)).To(Succeed())
				Expect(os.MkdirAll(filepath.Join(appDir, ".bp-config"), 0755)).To(Succeed())

				composerJSON := fmt.Sprintf(`{
    "name": "cloudfoundry/composer_version_selection",
    "description": "Regression fixture for issue #1220: composer.json requires the %s PHP line while composer.lock carries a stale %s package constraint",
    "require": {
        "php": "%s.*"
    }
}
`, targetLine, staleConstraint, targetLine)
				Expect(os.WriteFile(filepath.Join(appDir, "composer.json"), []byte(composerJSON), 0644)).To(Succeed())

				// A metapackage needs no download, so the fixture exercises PHP
				// version selection without pulling in real Composer dependencies.
				composerLock := fmt.Sprintf(`{
    "_readme": [
        "This file locks the dependencies of your project to a known state",
        "Read more about it at https://getcomposer.org/doc/01-basic-usage.md#installing-dependencies",
        "This file is @generated automatically"
    ],
    "content-hash": "",
    "packages": [
        {
            "name": "cloudfoundry/legacy-dependency",
            "version": "1.0.0",
            "type": "metapackage",
            "require": {
                "php": "%s"
            }
        }
    ],
    "packages-dev": [],
    "aliases": [],
    "minimum-stability": "stable",
    "stability-flags": [],
    "prefer-stable": false,
    "prefer-lowest": false,
    "platform": {},
    "platform-dev": [],
    "plugin-api-version": "2.2.0"
}
`, staleConstraint)
				Expect(os.WriteFile(filepath.Join(appDir, "composer.lock"), []byte(composerLock), 0644)).To(Succeed())

				// The stale lock cannot be installed against the newer PHP line, so
				// ignore platform requirements: this test covers buildpack version
				// selection, not Composer dependency resolution.
				optionsJSON := `{
    "COMPOSER_INSTALL_OPTIONS": ["--no-interaction", "--no-dev", "--ignore-platform-reqs"]
}
`
				Expect(os.WriteFile(filepath.Join(appDir, ".bp-config", "options.json"), []byte(optionsJSON), 0644)).To(Succeed())

				indexPHP := `<?php
// Regression test for https://github.com/cloudfoundry/php-buildpack/issues/1220
// Outputs the running PHP major.minor version so the integration test can assert
// that the line required by composer.json was selected, not the default.
echo 'PHP Version: ' . PHP_MAJOR_VERSION . '.' . PHP_MINOR_VERSION;
`
				Expect(os.WriteFile(filepath.Join(appDir, "htdocs", "index.php"), []byte(indexPHP), 0644)).To(Succeed())

				deployment, logs, err := platform.Deploy.Execute(name, appDir)
				Expect(err).NotTo(HaveOccurred())

				// Build log must show the composer.json constraint was read...
				Expect(logs.String()).To(ContainSubstring("Composer requires PHP " + targetLine + ".*"))
				// ...and that the required line was installed, not the default line.
				Expect(logs.String()).To(MatchRegexp(`Installing PHP ` + regexp.QuoteMeta(targetLine) + `\.\d+`))
				Expect(logs.String()).NotTo(MatchRegexp(`Installing PHP ` + regexp.QuoteMeta(defaultLine) + `\.\d+`))

				// The running app must confirm it executes on the required line.
				Eventually(deployment).Should(Serve(ContainSubstring("PHP Version: " + targetLine)))
			})
		})

		// Regression test for https://github.com/cloudfoundry/php-buildpack/issues/1265
		// COMPOSER_INSTALL_OPTIONS in options.json was silently ignored in v5 because
		// supply.go never wrote the parsed value into the extension Context.Data map.
		// As a result, composer always ran with the hardcoded default ["--no-interaction",
		// "--no-dev"], making it impossible to install dev dependencies via options.json.
		context("composer app with COMPOSER_INSTALL_OPTIONS set to --dev in options.json", func() {
			it("installs dev dependencies (issue #1265)", func() {
				deployment, logs, err := platform.Deploy.
					WithEnv(map[string]string{
						"COMPOSER_GITHUB_OAUTH_TOKEN": os.Getenv("COMPOSER_GITHUB_OAUTH_TOKEN"),
					}).
					Execute(name, filepath.Join(fixtures, "composer_install_options"))
				Expect(err).NotTo(HaveOccurred(), logs.String)

				// Staging log must NOT contain --no-dev, confirming the user option overrides the default
				Expect(logs.String()).NotTo(ContainSubstring("--no-dev"))

				// The running app confirms psr/log (a require-dev package) was installed
				Eventually(deployment).Should(Serve(ContainSubstring("dev dependencies installed")))
			})
		})

		if !settings.Cached {
			context("deployed with invalid COMPOSER_GITHUB_OAUTH_TOKEN", func() {
				it("logs warning", func() {
					_, logs, err := platform.Deploy.
						WithEnv(map[string]string{
							"COMPOSER_GITHUB_OAUTH_TOKEN": "badtoken123123",
						}).
						Execute(name, filepath.Join(fixtures, "composer_default"))
					Expect(err).NotTo(HaveOccurred())

					Eventually(logs.String()).Should(SatisfyAll(
						ContainSubstring("-----> The GitHub OAuth token supplied from $COMPOSER_GITHUB_OAUTH_TOKEN is invalid"),
					))
				})
			})
		}
	}
}

// phpReleaseLinesFromManifest returns the default PHP release line and all PHP
// release lines (major.minor) the buildpack ships for the current stack. Reading
// them from manifest.yml keeps integration tests valid when PHP versions are
// added or removed instead of pinning versions in test code or fixtures.
func phpReleaseLinesFromManifest(fixtures string) (string, []string, error) {
	data, err := os.ReadFile(filepath.Join(fixtures, "..", "manifest.yml"))
	if err != nil {
		return "", nil, err
	}

	var manifest struct {
		DefaultVersions []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
		} `yaml:"default_versions"`
		Dependencies []struct {
			Name     string   `yaml:"name"`
			Version  string   `yaml:"version"`
			CFStacks []string `yaml:"cf_stacks"`
		} `yaml:"dependencies"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return "", nil, err
	}

	var defaultLine string
	for _, v := range manifest.DefaultVersions {
		if v.Name == "php" {
			defaultLine = strings.TrimSuffix(v.Version, ".x")
		}
	}

	seen := map[string]bool{}
	var lines []string
	for _, d := range manifest.Dependencies {
		if d.Name != "php" {
			continue
		}
		if len(d.CFStacks) > 0 && !containsString(d.CFStacks, settings.Stack) {
			continue
		}
		parts := strings.Split(d.Version, ".")
		if len(parts) < 2 {
			continue
		}
		line := parts[0] + "." + parts[1]
		if !seen[line] {
			seen[line] = true
			lines = append(lines, line)
		}
	}
	sort.Slice(lines, func(i, j int) bool { return versionLineLess(lines[i], lines[j]) })

	if defaultLine == "" || len(lines) < 2 {
		return "", nil, fmt.Errorf("manifest.yml must define a default PHP line and at least two PHP lines for stack %q (default: %q, lines: %v)", settings.Stack, defaultLine, lines)
	}

	return defaultLine, lines, nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// versionLineLess compares release lines such as "8.9" and "8.10" numerically.
func versionLineLess(a, b string) bool {
	partsA := strings.Split(a, ".")
	partsB := strings.Split(b, ".")
	for i := 0; i < len(partsA) && i < len(partsB); i++ {
		ai, errA := strconv.Atoi(partsA[i])
		bi, errB := strconv.Atoi(partsB[i])
		if errA != nil || errB != nil {
			return partsA[i] < partsB[i]
		}
		if ai != bi {
			return ai < bi
		}
	}
	return len(partsA) < len(partsB)
}
