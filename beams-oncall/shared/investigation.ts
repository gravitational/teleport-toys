import { z } from "zod";

/** Written atomically after the investigator has finished and its artifacts exist. */
export const InvestigationResultSchema = z.discriminatedUnion("outcome", [
  z.object({ outcome: z.literal("drafted"), summary: z.string().min(1) }),
  z.object({ outcome: z.literal("no-change"), summary: z.string().min(1) }),
  z.object({ outcome: z.literal("failed"), error: z.string().min(1) }),
]);

export type InvestigationResult = z.infer<typeof InvestigationResultSchema>;
