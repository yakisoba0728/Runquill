// The jobs screen's saved views (views.ts): a menu in the page header that opens a view, saves the current filters and
// columns under a name, or deletes the view on screen. The column layout itself is kept here too, per user, so it
// survives a reload without a saved view.
import { Button, Dialog, Field, Input, Menu, toast, type ColumnVisibility } from "@yakihyuk0728/stratum-ui";
import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { navigate } from "../../router";
import { useUser } from "../../session";
import {
  activeView, dropView, maxName, pickParams, putView, readColumns, readViews, viewHref, writeColumns, writeViews,
  type ColumnLayout, type SavedView,
} from "./views";

const storage = () => {
  try {
    return window.localStorage;
  } catch {
    return undefined; // blocked by the browser: views last until the page is closed
  }
};

/** The user's views and column layout, read again when the signed-in user changes. The sample panel has its own. */
export function useJobViews(params: URLSearchParams) {
  const login = useUser()?.login ?? "sample";
  const [views, setViews] = useState(() => readViews(storage(), login));
  const [columns, setColumns] = useState(() => readColumns(storage(), login));
  const first = useRef(true);
  useEffect(() => {
    if (first.current) return void (first.current = false);
    setViews(readViews(storage(), login));
    setColumns(readColumns(storage(), login));
  }, [login]);
  const setTabColumns = (kind: keyof ColumnLayout, visibility: ColumnVisibility) => {
    const next = { ...columns, [kind]: visibility };
    setColumns(next);
    writeColumns(storage(), login, next);
  };
  const save = (name: string) => {
    const next = putView(views, { name, params: pickParams(params), columns });
    setViews(next);
    return writeViews(storage(), login, next);
  };
  const remove = (name: string) => {
    const next = dropView(views, name);
    setViews(next);
    writeViews(storage(), login, next);
  };
  const open = (view: SavedView) => {
    setColumns(view.columns);
    writeColumns(storage(), login, view.columns);
    navigate(viewHref(view));
  };
  const active = useMemo(() => activeView(views, params, columns), [views, params, columns]);
  return { views, columns, setTabColumns, save, remove, open, active };
}

export type JobViews = ReturnType<typeof useJobViews>;

export function ViewsMenu({ views }: { views: JobViews }) {
  const [saving, setSaving] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const { active } = views;
  return (
    <>
      <Menu align="end" trigger={
        <Button ref={trigger} variant="secondary" aria-label={active ? t("Saved views, showing {name}", { name: active.name }) : t("Saved views")}>
          {active ? t("View: {name}", { name: active.name }) : t("Views")}
        </Button>
      }>
        {views.views.length > 0 && <Menu.Label>{t("Saved views")}</Menu.Label>}
        {views.views.map((view) => (
          <Menu.Item key={view.name} aria-current={view === active || undefined} onSelect={() => views.open(view)}>{view.name}</Menu.Item>
        ))}
        {views.views.length > 0 && <Menu.Separator />}
        <Menu.Item onSelect={() => setSaving(true)}>{t("Save current view…")}</Menu.Item>
        {active && (
          <Menu.Item tone="danger" onSelect={() => {
            views.remove(active.name);
            toast(t("View “{name}” deleted.", { name: active.name }));
          }}>{t("Delete view “{name}”", { name: active.name })}</Menu.Item>
        )}
      </Menu>
      <SaveView open={saving} names={views.views.map((view) => view.name)} onOpenChange={(next) => {
        setSaving(next);
        if (!next) requestAnimationFrame(() => trigger.current?.focus());
      }} onSave={(name) => {
        if (!views.save(name)) toast(t("This browser did not keep the view. It lasts until the page is closed."), { tone: "warning" });
        else toast(t("View “{name}” saved.", { name }), { tone: "success" });
      }} />
    </>
  );
}

function SaveView({ open, names, onOpenChange, onSave }: {
  open: boolean; names: string[]; onOpenChange: (open: boolean) => void; onSave: (name: string) => void;
}) {
  const [name, setName] = useState("");
  useEffect(() => {
    if (open) setName("");
  }, [open]);
  const trimmed = name.trim();
  const replaces = names.some((other) => other.toLocaleLowerCase() === trimmed.toLocaleLowerCase());
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <form onSubmit={(event) => {
        event.preventDefault();
        if (!trimmed) return;
        onSave(trimmed);
        onOpenChange(false);
      }}>
        <Dialog.Body>
          <Dialog.Title>{t("Save current view")}</Dialog.Title>
          <Dialog.Description>{t("Keeps the tab, filters, grouping and columns in this browser for your account.")}</Dialog.Description>
          <Field label={t("View name")} required description={replaces ? t("Replaces the view with this name.") : undefined}>
            <Input data-autofocus value={name} onChange={(event) => setName(event.currentTarget.value)} required maxLength={maxName} autoComplete="off" />
          </Field>
        </Dialog.Body>
        <Dialog.Actions>
          <Button type="button" variant="secondary" onClick={() => onOpenChange(false)}>{t("Cancel")}</Button>
          <Button type="submit">{t("Save view")}</Button>
        </Dialog.Actions>
      </form>
    </Dialog>
  );
}
