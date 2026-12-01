import { subscriptionExpiryStatus } from "@/lib/subscription"
import { cn } from "@/lib/utils"

const SUBSCRIPTION_TONE_CLASS = {
  ok: 'border-border',
  warning: 'border-amber-500/50 text-amber-500',
  urgent: 'border-destructive/50 text-destructive',
  expired: 'border-destructive/50 text-destructive',
}

// SubscriptionExpiryChip shows "Expires in 45 days" for an indexer or provider
// that carries a subscription_expires_at date, amber from 30 days and red from
// 7. It renders nothing for an empty or malformed date.
export function SubscriptionExpiryChip({ value, className }) {
  const subscription = subscriptionExpiryStatus(value)
  if (!subscription) return null
  return (
    <span
      className={cn('rounded-full border px-2 py-1', SUBSCRIPTION_TONE_CLASS[subscription.tone], className)}
      title={`Subscription expires ${value.trim()}`}
    >
      {subscription.label}
    </span>
  )
}
