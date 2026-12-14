/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	"slices"
	"strings"
)

var (
	platformEnvPrefixes = []string{"AGENTZ_", "OPENCODE_"}
	platformEnvNames    = []string{
		"PATH", "HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS",
		"OTEL_RESOURCE_ATTRIBUTES",
	}
)

// IsPlatformEnvName reports whether the platform owns an Agent container
// environment variable of that name, in any case. A user value would be
// ignored or would break the runtime and its egress.
func IsPlatformEnvName(name string) bool {
	name = strings.ToUpper(name)
	if slices.Contains(platformEnvNames, name) {
		return true
	}
	return slices.ContainsFunc(platformEnvPrefixes, func(prefix string) bool {
		return strings.HasPrefix(name, prefix)
	})
}
