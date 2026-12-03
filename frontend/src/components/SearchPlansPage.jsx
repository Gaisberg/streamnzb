import { useMemo } from "react"
import { Card, CardContent } from "@/components/ui/card"
import { PageIntro, PageToolbar } from "@/components/ui/page"
import { TooltipProvider } from "@/components/ui/tooltip"
import { ProfileManager } from "@/components/ProfileManager"
import { QueryDraftFields } from "@/components/SearchQuerySettings"
import { defaultQueryName, emptyDraft, extractScopedQueryFieldErrors, normalizeSearchPlan, persistableDraft, summarizeQuery } from "@/lib/searchPlan"
import { nameKey, usageByName } from "@/lib/usage"

const LIST_FIELD = { movie: "movie_search_queries", series: "series_search_queries" }

// settlePlan is the one shape a plan has on this page, both as listed and as
// saved: the editor's persistable form (deduped attempts, canonical title
// languages) in normalizeSearchPlan's shape. Listing and saving through the
// same function is what lets useProfileDrafts tell a real edit from a re-read.
function settlePlan(kind, plan) {
  const next = normalizeSearchPlan(kind, persistableDraft(kind, plan))
  // The limit input allows typing a negative; 0 is "no limit".
  next.search_result_limit = Math.max(0, next.search_result_limit)
  return next
}

function summarize(kind) {
  return (plan) => {
    const { primary, validation } = summarizeQuery(plan, kind)
    return [primary.join(" → "), validation[0]].filter(Boolean).join(" · ")
  }
}

function describeDelete(profile) {
  return `Delete “${profile?.name || ""}”? No stream uses it, so nothing else changes.`
}

// A stream bound to a plan that no longer exists is refused by the backend,
// so a plan in use cannot go until the streams stop naming it.
function deleteBlockedReason(profile, usage) {
  const used = usage[nameKey(profile?.name)]
  if (!used?.length) return ""
  return `“${profile.name}” cannot be deleted while assigned to stream(s): ${used.join(", ")}. Remove it from those streams first.`
}

// SearchPlansPage edits one kind's search plans — movie or series — as a
// master/detail list, like the Filters, Formatting and Metadata pages.
export function SearchPlansPage({ config, kind, onPersist, isSaving, saveStatus, views }) {
  const field = LIST_FIELD[kind] || LIST_FIELD.movie
  const isMovie = field === LIST_FIELD.movie
  const profiles = useMemo(() => (config?.[field] || []).map((plan) => settlePlan(kind, plan)), [config, field, kind])
  const usage = useMemo(() => usageByName(config?.streams, (stream) => stream[field]), [config, field])
  const onSave = (next) => onPersist({ [field]: next })

  return (
    <div className="space-y-6">
      {views && <PageToolbar>{views}</PageToolbar>}
      <PageIntro>
        A search plan is the list of questions a stream asks indexers for {isMovie ? "a movie" : "an episode"}, in
        order — when to stop asking and which results to accept. Streams pick their plans on the Streams page.
      </PageIntro>

      <TooltipProvider delayDuration={100}>
        <ProfileManager
          profiles={profiles}
          onSave={onSave}
          usage={usage}
          summarize={summarize(kind)}
          newProfile={(name) => settlePlan(kind, { ...emptyDraft(kind), name })}
          newProfileBaseName={defaultQueryName(kind, profiles.length)}
          normalizeOnSave={(plan) => settlePlan(kind, plan)}
          describeDelete={describeDelete}
          deleteBlockedReason={deleteBlockedReason}
          entityLabel="search plan"
          addButtonLabel="New plan"
          emptyText={`No ${isMovie ? "movie" : "TV"} search plans yet.`}
          isSaving={isSaving}
          saveStatus={saveStatus}
          renderEditor={(draft, setDraft, { index }) => (
            <Card className="border border-border bg-card">
              <CardContent className="pt-6">
                <QueryDraftFields
                  kind={kind}
                  draft={draft}
                  setDraft={setDraft}
                  editing
                  showName={false}
                  fieldErrors={
                    saveStatus?.type === "error" ? extractScopedQueryFieldErrors(saveStatus.errors, kind, index) : {}
                  }
                />
              </CardContent>
            </Card>
          )}
        />
      </TooltipProvider>
    </div>
  )
}
