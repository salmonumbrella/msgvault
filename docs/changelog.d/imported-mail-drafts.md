### Bug fixes

- An unsent draft imported from mbox, Maildir, or Apple Mail no longer counts as
  your reply or as your last contact with someone. A question you still owe an
  answer now stays in your open loops. Existing mbox and Maildir archives are
  repaired when you upgrade. For Apple Mail archives, run the same `import-emlx`
  command once more; that run reads every file once, including unchanged ones.
  If a Maildir has a folder named exactly `DRAFT`, the upgrade can miss drafts
  anywhere in that archive. In rare cases it can also mark an ordinary message as
  unsent when identical copies are in that folder and another one. In a folder
  named `TRASH`, `STARRED`, `PASSED`, `REPLIED`, or `UNREAD`, it can miss that
  folder's drafts. Run `import-maildir` on that Maildir again to mark missed
  drafts; this does not clear a wrong mark.
