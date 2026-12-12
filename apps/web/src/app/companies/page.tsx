"use client";

import { useSession } from "@clerk/nextjs";
import { CompaniesView } from "../_components/CompaniesView";

export default function CompaniesPage() {
  const { session, isLoaded } = useSession();
  if (!isLoaded) {
    return <main className="page-shell"><p className="loading" role="status">Checking your sign-in…</p></main>;
  }
  return <CompaniesView session={session ?? null} />;
}
