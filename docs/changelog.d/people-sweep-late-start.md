### Bug fixes

- Skip a scheduled people sweep when the scheduler dispatches it more than an
  hour late, so waking a computer in the morning won't start an overdue
  overnight sweep.
