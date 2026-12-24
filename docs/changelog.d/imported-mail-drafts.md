### Bug fixes

- An unsent draft imported from mbox, Maildir, or Apple Mail no longer counts as
  your reply or as your last contact with someone. A question you still owe an
  answer now stays in your open loops. Existing mbox and Maildir archives are
  repaired when you upgrade. For Apple Mail archives, run the same `import-emlx`
  command once more; that run reads every file once, including unchanged ones.
  The upgrade can miss drafts in a Maildir folder named like a flag (`DRAFT`,
  `TRASH`, or `STARRED`). Run `import-maildir` on that Maildir again to mark
  them.
