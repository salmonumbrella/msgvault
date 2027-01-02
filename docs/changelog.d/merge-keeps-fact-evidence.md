### Bug fixes

- Merging two people now keeps the evidence behind the second person's automatic facts. If you delete a message, the next sweep removes the values that only it supported, and undoing the merge returns the evidence to the second person. Earlier merges lost this evidence for good; run `msgvault person facts without-evidence` to list the values to check.
