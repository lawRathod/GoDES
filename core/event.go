package core

// Event is the callback scheduled for execution at a specific simulation time.
type Event func(*Simulation)
