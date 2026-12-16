import { PlayCircle, Zap } from "lucide-react"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { formatCount, formatMb, formatPercent } from "@/lib/statistics"
import { StatGrid, StatTile } from "./parts"

// LatencyCard shows one latency distribution: the three percentiles as stat
// figures, with min / avg / max as a quieter line beneath.
function LatencyCard({ icon: Icon, title, description, summary, emptyText }) {
  const total = summary?.total
  const ms = (v) => `${v.toFixed(0)} ms`
  return (
    <Card className="overflow-hidden">
      <CardHeader>
        <div className="flex items-center gap-2">
          <Icon className="size-5 text-primary" />
          <CardTitle>{title}</CardTitle>
        </div>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <CardContent>
        {total?.sample_count > 0 ? (
          <div className="space-y-4">
            <dl className="grid grid-cols-3 gap-4">
              {[['p50', total.p50_ms], ['p95', total.p95_ms], ['p99', total.p99_ms]].map(([label, value]) => (
                <div key={label} className="space-y-1">
                  <dt className="eyebrow">{label}</dt>
                  <dd className="text-2xl font-semibold tabular-nums">{ms(value)}</dd>
                </div>
              ))}
            </dl>
            <dl className="flex flex-wrap gap-x-6 gap-y-1 border-t border-border pt-4 text-xs">
              {[['Min', total.min_ms], ['Avg', total.avg_ms], ['Max', total.max_ms]].map(([label, value]) => (
                <div key={label} className="flex gap-1.5">
                  <dt className="text-muted-foreground">{label}</dt>
                  <dd className="font-medium tabular-nums">{ms(value)}</dd>
                </div>
              ))}
            </dl>
            <p className="text-xs text-muted-foreground">
              {formatCount(total.sample_count)} samples since the last restart; not affected by the date range.
            </p>
          </div>
        ) : (
          <p className="py-8 text-center text-sm text-muted-foreground">{emptyText}</p>
        )}
      </CardContent>
    </Card>
  )
}

// OverviewTab answers "how has StreamNZB been doing overall?" — installation
// totals only; per-indexer and per-provider detail lives in their own tabs.
export function OverviewTab({ indexerSummary, providerSummary, perfStats }) {
  const grabSamples = indexerSummary.grabSuccess + indexerSummary.grabFailure
  return (
    <div className="flex flex-col gap-4 md:gap-6">
      <StatGrid>
        <StatTile
          label="Searches"
          value={formatCount(indexerSummary.searches)}
          detail={`${formatCount(indexerSummary.apiHits)} indexer API hits`}
        />
        <StatTile
          label="Grab success"
          value={formatPercent(indexerSummary.grabSuccessPercent)}
          detail={grabSamples > 0
            ? `${formatCount(indexerSummary.grabSuccess)} played / ${formatCount(indexerSummary.grabFailure)} failed`
            : `${formatCount(indexerSummary.grabs)} NZBs grabbed`}
          hint="Share of grabbed NZBs that went on to play."
        />
        <StatTile
          label="Downloaded"
          value={formatMb(providerSummary.downloadedMb)}
          detail={providerSummary.top
            ? `Most from ${providerSummary.top.name} (${providerSummary.top.sharePercent.toFixed(0)}%)`
            : 'No traffic in range'}
        />
        <StatTile
          label="Article availability"
          value={formatPercent(providerSummary.availabilityPercent)}
          detail={providerSummary.articles > 0
            ? `${formatCount(providerSummary.articlesMissing)} of ${formatCount(providerSummary.articles)} missing`
            : 'No articles fetched'}
          hint="Share of article requests that a provider could serve."
        />
        <StatTile
          label="Active indexers"
          value={`${indexerSummary.active} / ${indexerSummary.count}`}
          detail="Searched or grabbed in range"
        />
        <StatTile
          label="Active providers"
          value={`${providerSummary.active} / ${providerSummary.count}`}
          detail="Served data in range"
        />
      </StatGrid>

      <div className="grid gap-4 md:grid-cols-2">
        <LatencyCard
          icon={Zap}
          title="API response time (/stream)"
          description="Stremio stream query latency percentiles."
          summary={perfStats?.stream_summary}
          emptyText="No /stream requests recorded yet."
        />
        <LatencyCard
          icon={PlayCircle}
          title="Playback start time (TTFF)"
          description="Time to First Frame from play request to video stream output."
          summary={perfStats?.ttff_summary}
          emptyText="No playback sessions recorded yet."
        />
      </div>
    </div>
  )
}
