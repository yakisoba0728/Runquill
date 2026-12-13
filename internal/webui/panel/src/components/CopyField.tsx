// G9: a read-only value with a copy button (v1 copyButton). Stratum's copyText also copies where the Clipboard API is
// missing (a panel reached over plain HTTP); when both ways are refused it selects the text for a manual copy. The
// result goes to report, an inline status line, because the field sits in a modal dialog.
import { Button, copyText, Field, Input } from "@yakihyuk0728/stratum-ui";
import { useRef } from "react";
import { t } from "../i18n";

export function CopyField({ label, value, copyLabel, copied = "Command copied.", description, report, autoFocus }: {
  label: string; value: string; copyLabel: string; copied?: string; description?: string; report: (text: string) => void; autoFocus?: boolean;
}) {
  const input = useRef<HTMLInputElement>(null);
  const copy = async (button: HTMLElement) => {
    if (await copyText(value, button)) {
      report(t(copied));
      return;
    }
    input.current?.focus();
    input.current?.select();
    report(t("Copy the selected text."));
  };
  return (
    <div className="copy-field">
      <Field label={label} description={description} className="filter-grow">
        <Input ref={input} readOnly value={value} className="font-mono" data-autofocus={autoFocus || undefined}
          onFocus={(event) => event.currentTarget.select()} spellCheck={false} />
      </Field>
      <Button type="button" variant="secondary" onClick={(event) => void copy(event.currentTarget)}>{copyLabel}</Button>
    </div>
  );
}
