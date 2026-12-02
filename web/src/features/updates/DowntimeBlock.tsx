import { cx } from '../../components'
import { IconData, IconEndpoints, IconInfo, IconPods, IconSystem, IconTimer, type IconComponent } from '../../icons'
import type { Downtime, ReleaseView } from '../../lib/updates'

/**
 * What an update interrupts, in the server's own words. The summary leads,
 * big, then one line per area. Shown on the release card and repeated in every
 * confirm dialog so nobody starts an update without reading it.
 */
export function DowntimeBlock({
  downtime: d,
  impact,
  compact,
  title = 'What to expect',
}: {
  downtime: Downtime
  impact?: ReleaseView['impact']
  compact?: boolean
  title?: string
}) {
  const zero = d.consoleSeconds === 0 && d.podsImpact === 'none'
  return (
    <section className={cx('downtime', zero && 'downtime--zero', compact && 'downtime--compact')} aria-label="Expected downtime">
      <div className="downtime__head">
        <IconTimer size={16} />
        <span>{title}</span>
      </div>
      <p className="downtime__summary">{d.summary}</p>
      <ul className="downtime__lines">
        <Line icon={IconSystem} label="Console and API" text={d.console} />
        <Line icon={IconPods} label="Pods" text={d.pods} />
        {d.connections && <Line icon={IconEndpoints} label="Connections" text={d.connections} />}
        {impact?.stateMigration && (
          <Line
            icon={IconData}
            label="Stored data"
            text="Migrates stored data. It is backed up first and restored automatically if the update is rolled back."
          />
        )}
        {impact?.notes && <Line icon={IconInfo} label="Also" text={impact.notes} />}
      </ul>
    </section>
  )
}

function Line({ icon: Icon, label, text }: { icon: IconComponent; label: string; text: string }) {
  return (
    <li className="downtime__line">
      <Icon size={18} />
      <div>
        <span className="downtime__label">{label}</span>
        <span className="downtime__text">{text}</span>
      </div>
    </li>
  )
}
