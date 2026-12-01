# a stand-in for an agent mid-task: works through 120 steps, keeping what it
# has learned in memory (nothing of it is on disk) and logging each step
import os, time, random
notes = []                       # lives only in this process's memory
rng = random.Random(42)
for step in range(1, 121):
    notes.append(rng.randint(0, 10**6))
    with open("/root/progress.log", "a") as f:
        f.write(f"pid {os.getpid()} step {step} notes-in-memory {len(notes)} checksum {sum(notes) % 99991}\n")
    time.sleep(0.5)
