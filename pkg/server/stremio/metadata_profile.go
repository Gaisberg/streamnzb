package stremio

import (
	"strings"

	"streamnzb/pkg/auth"
	"streamnzb/pkg/core/config"
	"streamnzb/pkg/core/logger"
)

// metadataProfileFor resolves the metadata profile serving one stream's
// request, or nil when metadata is off for that stream: the global
// METADATA_ENABLED kill-switch is down, the stream has no binding, or the
// bound name no longer exists (config validation prevents that, but a stale
// name degrades to metadata-off rather than erroring).
//
// The admin token authenticates as a synthesized stream that exists in no
// config and so can never carry a binding; it falls back to the Default
// profile, else the first profile, so the admin's own install keeps its
// catalogs after the profile migration.
func (s *Server) metadataProfileFor(stream *auth.Stream) *config.MetadataProfileConfig {
	p, unresolved := metadataProfileIn(s.currentConfig(), stream)
	if unresolved {
		logger.Warn("Stream references unknown metadata profile; metadata off for this stream",
			"stream", streamLogName(stream), "profile", strings.TrimSpace(stream.MetadataProfileName))
	}
	return p
}

// metadataProfileIn is metadataProfileFor against one config view. unresolved
// reports a stream bound to a profile that view does not have: metadataProfileFor
// degrades that to metadata-off, a caller that enforces a parental cap must not.
func metadataProfileIn(cfg *config.Config, stream *auth.Stream) (p *config.MetadataProfileConfig, unresolved bool) {
	if cfg == nil || !cfg.EffectiveMetadataEnabled() {
		return nil, false
	}
	return boundProfileIn(cfg, stream)
}

// boundProfileIn resolves the stream's binding whatever the global metadata
// switch says. The switch turns metadata presentation off; a caller that
// enforces a parental cap (subtitles) must not read it as "no cap".
func boundProfileIn(cfg *config.Config, stream *auth.Stream) (p *config.MetadataProfileConfig, unresolved bool) {
	if cfg == nil || stream == nil {
		return nil, false
	}
	name := strings.TrimSpace(stream.MetadataProfileName)
	if name == "" {
		if stream.Username == cfg.GetAdminUsername() {
			if p := cfg.MetadataProfileByName(config.DefaultMetadataProfileName); p != nil {
				return p, false
			}
			if len(cfg.MetadataProfiles) > 0 {
				return &cfg.MetadataProfiles[0], false
			}
		}
		return nil, false
	}
	p = cfg.MetadataProfileByName(name)
	return p, p == nil
}
