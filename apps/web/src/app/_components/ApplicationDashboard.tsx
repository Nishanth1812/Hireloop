"use client";

import { useEffect, useRef, useState } from "react";
import type { FormEvent, ReactNode } from "react";
import Link from "next/link";
import { SignOutButton } from "@clerk/nextjs";
import { STAGE_CHOICES, stageLabel, type Application, type ApplicationFilters, type ApplicationPage, type EmailIdentity, type Task, type TaskPage } from "@/lib/api";
import type { TodayView } from "@/lib/tasks";
import { ApplicationCaptureForm } from "./ApplicationCaptureForm";
import { ApplicationEditForm } from "./ApplicationEditForm";
import { AccountDataControls } from "./AccountDataControls";
import { ApplicationFilterBar } from "./ApplicationFilterBar";
import { ApplicationList } from "./ApplicationList";
import { NotificationControl } from "./NotificationControl";
import { TaskForm } from "./TaskForm";
import { TodayPanel } from "./TodayPanel";
import { RecommendationsPanel } from "./RecommendationsPanel";
import { ThemeControl } from "./ThemeControl";
import { ForwardingAliasPanel } from "./ForwardingAliasPanel";
import { EmailIdentityPanel } from "./EmailIdentityPanel";
import { addEmailIdentity, createForwardingAlias, getForwardingAlias, listEmailIdentities, resendEmailIdentityVerification, revokeForwardingAlias, rotateForwardingAlias, verifyEmailIdentity } from "@/lib/api";

export type TaskDraft = { application: Application; task: Task | null };

type Props = {
  email: string;
  result: ApplicationPage;
  filters: ApplicationFilters;
  page: number;
  hasPrevious: boolean;
  hasNext: boolean;
  loading: boolean;
  loadError: boolean;
  saving: boolean;
  busyId: string;
  editingApplication: Application | null;
  taskPage: TaskPage;
  taskPageIndex: number;
  taskHasPrevious: boolean;
  taskHasNext: boolean;
  taskLoading: boolean;
  taskLoadError: boolean;
  tasksShowAll: boolean;
  taskGroup: TodayView;
  taskBusyId: string;
  taskDraft: TaskDraft | null;
  error: string;
  notice: string;
  notificationEnabled: boolean | null;
  notificationLoading: boolean;
  notificationSaving: boolean;
  notificationError: string;
  notificationNotice: string;
  onNotificationChange: (enabled: boolean) => void;
  accountGetToken: () => Promise<string>;
  onAccountDeletionAccepted: () => Promise<void>;
  onCreate: (event: FormEvent<HTMLFormElement>) => void;
  onStatusChange: (application: Application, status: Application["status"]) => void;
  onEdit: (application: Application) => void;
  onCancelEdit: () => void;
  onSaveEdit: (event: FormEvent<HTMLFormElement>, id: string) => void;
  onRemove: (application: Application) => void;
  onAddTask: (application: Application) => void;
  onApplyFilters: (filters: ApplicationFilters) => void;
  onClearFilters: () => void;
  onPrevious: () => void;
  onNext: () => void;
  onToggleFinished: () => void;
  onTaskGroupChange: (group: TodayView) => void;
  onTaskPrevious: () => void;
  onTaskNext: () => void;
  onRetryApplications: () => void;
  onRetryTasks: () => void;
  onEditTask: (task: Task, application?: Application) => void;
  onSaveTask: (event: FormEvent<HTMLFormElement>, id?: string) => void;
  onCancelTaskEdit: () => void;
  onCompleteTask: (task: Task) => void;
  onCancelTask: (task: Task) => void;
  onReopenTask: (task: Task) => void;
  onExport: (task: Task) => void;
  csvImportOpen: boolean;
  onOpenCsvImport: () => void;
  csvImportPanel: ReactNode;
  intakeOpen: boolean;
  onOpenIntake: () => void;
  intakePanel: ReactNode;
  reviewOpen: boolean;
  onOpenReview: () => void;
  reviewPanel: ReactNode;
  resumeOpen?: boolean;
  onOpenResume?: () => void;
  resumePanel?: ReactNode;
  evidenceOpen?: boolean;
  onOpenEvidence?: () => void;
  evidencePanel?: ReactNode;
  discoveryOpen?: boolean;
  onOpenDiscovery?: () => void;
  discoveryPanel?: ReactNode;
};

export function ApplicationDashboard({
  email, result, filters, page, hasPrevious, hasNext, loading, loadError, saving, busyId, editingApplication,
  taskPage, taskPageIndex, taskHasPrevious, taskHasNext, taskLoading, taskLoadError, tasksShowAll, taskGroup, taskBusyId, taskDraft, error, notice,
  notificationEnabled, notificationLoading, notificationSaving, notificationError, notificationNotice, onNotificationChange,
  accountGetToken, onAccountDeletionAccepted,
  onCreate, onStatusChange, onEdit, onCancelEdit, onSaveEdit, onRemove, onAddTask, onApplyFilters, onClearFilters,
  onPrevious, onNext, onToggleFinished, onTaskGroupChange, onTaskPrevious, onTaskNext, onRetryApplications, onRetryTasks, onEditTask, onSaveTask, onCancelTaskEdit, onCompleteTask, onCancelTask, onReopenTask, onExport,
  csvImportOpen, onOpenCsvImport, csvImportPanel,
  intakeOpen, onOpenIntake, intakePanel,
  reviewOpen, onOpenReview, reviewPanel,
  resumeOpen = false, onOpenResume, resumePanel,
  evidenceOpen = false, onOpenEvidence, evidencePanel,
  discoveryOpen = false, onOpenDiscovery, discoveryPanel,
}: Props) {
  // The list total respects every active filter; stage counts span all stages.
  const total = result.total;
  const lastEditingId = useRef("");
  const [emailIdentities, setEmailIdentities] = useState<EmailIdentity[] | null | undefined>(undefined);
  const editingId = editingApplication?.id ?? "";
  const captureUnavailable = saving || !!editingApplication || !!taskDraft;

  useEffect(() => {
    if (editingId) {
      document.getElementById("edit-company")?.focus();
    } else if (lastEditingId.current) {
      document.getElementById(`edit-button-${lastEditingId.current}`)?.focus();
    }
    lastEditingId.current = editingId;
  }, [editingId]);

  return (
    <main className="page-shell">
      <a className="skip-link" href="#main-content">Skip to main content</a>
      <header className="topbar">
        <Link className="wordmark" href="/" aria-label="Hireloop home"><span className="brand-mark">H</span>hireloop</Link>
        <div className="account-menu">
          <span className="account-email" title={email}>{email}</span>
          <ThemeControl />
          <Link className="button quiet" href="/companies">Companies</Link>
          <SignOutButton><button className="button quiet" type="button">Sign out</button></SignOutButton>
        </div>
      </header>

      <section className="welcome-row" id="main-content" tabIndex={-1}>
        <div>
          <p className="eyebrow">Your job search</p>
          <h1>Applications</h1>
          <p className="muted">A calm place to keep track of every opportunity.</p>
        </div>
        <div className="summary" role="group" aria-label="Application counts">
          <div><strong>{total}</strong><span>Total</span></div>
          <div><strong>{result.counts.saved}</strong><span>Saved</span></div>
          <div><strong>{result.counts.applied}</strong><span>Applied</span></div>
          {STAGE_CHOICES.slice(2).filter((stage) => result.counts[stage] > 0).map((stage) => (
            <div key={stage}><strong>{result.counts[stage]}</strong><span>{stageLabel(stage)}</span></div>
          ))}
        </div>
        <button
          className="button primary add-application-cta"
          type="button"
          disabled={captureUnavailable}
          aria-describedby={captureUnavailable ? "add-application-disabled" : undefined}
          onClick={() => {
            const company = document.getElementById("company");
            company?.scrollIntoView?.({ behavior: "smooth", block: "center" });
            company?.focus();
          }}
        >
          Add application
        </button>
        <button
          className="button quiet csv-import-cta"
          type="button"
          disabled={captureUnavailable && !csvImportOpen}
          aria-expanded={csvImportOpen}
          aria-controls="csv-import-panel"
          aria-describedby={captureUnavailable ? "csv-import-disabled" : undefined}
          onClick={onOpenCsvImport}
        >
          Import CSV
        </button>
        <button
          className="button quiet intake-cta"
          type="button"
          disabled={captureUnavailable && !intakeOpen}
          aria-expanded={intakeOpen}
          aria-controls="intake-panel-container"
          aria-describedby={captureUnavailable ? "intake-disabled" : undefined}
          onClick={onOpenIntake}
        >
          Capture an update
        </button>
        <button
          className="button quiet review-cta"
          type="button"
          disabled={captureUnavailable && !reviewOpen}
          aria-expanded={reviewOpen}
          aria-controls="review-panel-container"
          aria-describedby={captureUnavailable ? "review-disabled" : undefined}
          onClick={onOpenReview}
        >
          Review inbox
        </button>
        <button
          className="button quiet resume-cta"
          type="button"
          disabled={captureUnavailable && !resumeOpen}
          aria-expanded={resumeOpen}
          aria-controls="resume-panel-container"
          aria-describedby={captureUnavailable ? "resume-disabled" : undefined}
          onClick={onOpenResume}
        >
          Master résumé
        </button>
        <button
          className="button quiet evidence-cta"
          type="button"
          disabled={captureUnavailable && !evidenceOpen}
          aria-expanded={evidenceOpen}
          aria-controls="evidence-panel-container"
          aria-describedby={captureUnavailable ? "evidence-disabled" : undefined}
          onClick={onOpenEvidence}
        >
          Evidence library
        </button>
        <button
          className="button quiet discovery-cta"
          type="button"
          disabled={captureUnavailable && !discoveryOpen}
          aria-expanded={discoveryOpen}
          aria-controls="discovery-panel-container"
          aria-describedby={captureUnavailable ? "discovery-disabled" : undefined}
          onClick={onOpenDiscovery}
        >
          Job discovery
        </button>
        {captureUnavailable && (
          <>
            <span id="add-application-disabled" className="visually-hidden">Close the current form before adding an application.</span>
            <span id="csv-import-disabled" className="visually-hidden">Close the current form before importing a CSV.</span>
            <span id="intake-disabled" className="visually-hidden">Close the current form before capturing an update.</span>
            <span id="review-disabled" className="visually-hidden">Close the current form before reviewing updates.</span>
            <span id="resume-disabled" className="visually-hidden">Close the current form before editing the master résumé.</span>
            <span id="evidence-disabled" className="visually-hidden">Close the current form before editing the evidence library.</span>
            <span id="discovery-disabled" className="visually-hidden">Close the current form before opening job discovery.</span>
          </>
        )}
      </section>

      <NotificationControl
        enabled={notificationEnabled}
        loading={notificationLoading}
        saving={notificationSaving}
        error={notificationError}
        notice={notificationNotice}
        onChange={onNotificationChange}
      />

      <AccountDataControls getToken={accountGetToken} onDeletionAccepted={onAccountDeletionAccepted} />
      <EmailIdentityPanel
        get={async () => listEmailIdentities(await accountGetToken())}
        add={async (address, label) => addEmailIdentity(await accountGetToken(), address, label)}
        verify={async (id, code) => verifyEmailIdentity(await accountGetToken(), id, code)}
        resend={async (id) => resendEmailIdentityVerification(await accountGetToken(), id)}
        onIdentitiesChange={setEmailIdentities}
      />
      <ForwardingAliasPanel
        get={async () => getForwardingAlias(await accountGetToken())}
        create={async () => createForwardingAlias(await accountGetToken())}
        rotate={async () => rotateForwardingAlias(await accountGetToken())}
        revoke={async () => revokeForwardingAlias(await accountGetToken())}
      />

      {csvImportOpen && <div id="csv-import-panel">{csvImportPanel}</div>}
      {intakeOpen && <div id="intake-panel-container">{intakePanel}</div>}
      {reviewOpen && <div id="review-panel-container">{reviewPanel}</div>}
      {resumeOpen && <div id="resume-panel-container">{resumePanel}</div>}
      {evidenceOpen && <div id="evidence-panel-container">{evidencePanel}</div>}
      {discoveryOpen && <div id="discovery-panel-container">{discoveryPanel}</div>}

      {error && <p className="message error-message" role="alert">{error}</p>}
      {notice && <p className="message success-message" role="status">{notice}</p>}

      <RecommendationsPanel applications={result.items} accountWide getToken={accountGetToken} onTaskCreated={onRetryTasks} refreshKey={taskPage} />

      <TodayPanel
        tasks={taskPage.items}
        reminderStatus={taskPage.reminder_status}
        reminderStatusAvailable={taskPage.reminder_status !== undefined}
        applications={result.items}
        emailIdentities={emailIdentities}
        total={taskPage.total}
        page={taskPageIndex + 1}
        hasPrevious={taskHasPrevious}
        hasNext={taskHasNext}
        loading={taskLoading}
        loadError={taskLoadError}
        showAll={tasksShowAll}
        group={taskGroup}
        groupCounts={taskPage.group_counts}
        busyId={taskBusyId}
        onToggleFinished={onToggleFinished}
        onGroupChange={onTaskGroupChange}
        onPrevious={onTaskPrevious}
        onNext={onTaskNext}
        onEdit={onEditTask}
        onComplete={onCompleteTask}
        onCancel={onCancelTask}
        onReopen={onReopenTask}
        onExport={onExport}
        onRetry={onRetryTasks}
      />

      <div className="workspace">
        <div className="list-column">
          <ApplicationFilterBar
            filters={filters}
            disabled={loading || saving}
            onApply={onApplyFilters}
            onClear={onClearFilters}
          />
          <ApplicationList
            result={result}
            filters={filters}
            page={page}
            hasPrevious={hasPrevious}
            hasNext={hasNext}
            loading={loading}
            loadError={loadError}
            busyId={busyId}
            saving={saving}
            editingId={editingApplication?.id ?? ""}
            onStatusChange={onStatusChange}
            onEdit={onEdit}
            onRemove={onRemove}
            onAddTask={onAddTask}
            onPrevious={onPrevious}
            onNext={onNext}
            onClearFilters={onClearFilters}
            onRetry={onRetryApplications}
          />
        </div>
        <ApplicationCaptureForm saving={saving} hidden={!!editingApplication || !!taskDraft} onSubmit={onCreate} />
        {editingApplication && (
          <ApplicationEditForm
            application={editingApplication}
            saving={saving}
            onSave={onSaveEdit}
            onCancel={onCancelEdit}
          />
        )}
        {taskDraft && (
          <TaskForm
            key={taskDraft.task?.id ?? taskDraft.application.id}
            application={taskDraft.application}
            task={taskDraft.task}
            applications={result.items}
            saving={saving}
            onSave={onSaveTask}
            onCancel={onCancelTaskEdit}
          />
        )}
      </div>
      <footer className="footer-note">Hireloop keeps your job search organized, one next step at a time.</footer>
    </main>
  );
}
