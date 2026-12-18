import { t } from "../../i18n";
import { Button } from "../../ui/atoms";

export function UsageRetry({ onRetry }: { onRetry: () => void }) {
  return <Button size="sm" className="pointer-coarse:min-h-11" icon="retry" onClick={onRetry}>{t("tasks-core.retry")}</Button>;
}
