// Changing to a private surface is a separate decision from sending a message or approving a turn.
import { useState } from "react";
import { t } from "../../i18n";
import { cardState } from "../../lib/card-focus";
import { href, onLinkClick, type Route } from "../../lib/router";
import { Button } from "../../ui/atoms";

export function CollabRouteConfirm({ to, prompt, label }: {
  to: Route;
  prompt: string;
  label: string;
}) {
  const [choosing, setChoosing] = useState(true);
  const expand = () => setChoosing(true);
  const cancel = () => setChoosing(false);
  const confirm = (e: React.MouseEvent<HTMLAnchorElement>) => {
    setChoosing(false);
    onLinkClick(e, to, to.name === "request" ? cardState(to.id) : null);
  };
  // Staying in the group keeps the pending decision or receipt available without opening private content.
  if (!choosing) {
    return <Button tone="quiet" size="sm" expanded={false} onClick={expand}>{label}</Button>;
  }
  return (
    <span role="group" aria-label={prompt} className="inline-flex min-w-0 flex-wrap items-center gap-2 text-submeta text-ink-2">
      <span className="min-w-0 break-words">{prompt}</span>
      <Button tone="secondary" size="sm" onClick={cancel}>{t("messages.collab_stay")}</Button>
      <a href={href(to)} onClick={confirm} className="font-medium text-accent underline">{label}</a>
    </span>
  );
}
