// Package gate provides the gate execution framework for pipeline reliability.
// Gates verify stage outputs against typed contracts. Plugins register gate
// families; core runs them and tracks effectiveness via Gate Analysis metrics
// (omega, Gamma, rho, redundancy).
package gate
