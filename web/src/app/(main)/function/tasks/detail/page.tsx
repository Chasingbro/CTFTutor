"use client";

import * as React from "react";

import { useRouter, useSearchParams } from "next/navigation";

function LegacyTaskDetailRedirect() {
  const router = useRouter();
  const searchParams = useSearchParams();
  React.useEffect(() => {
    const qs = searchParams.toString();
    router.replace(qs ? `/ctf/challenges/detail?${qs}` : "/ctf/challenges");
  }, [router, searchParams]);
  return null;
}

export default function LegacyTaskDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <LegacyTaskDetailRedirect />
    </React.Suspense>
  );
}
