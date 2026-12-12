"use client";

import { useState } from "react";
import {
  Bell,
  Bot,
  Check,
  CircleHelp,
  ListChecks,
  Menu,
  Send,
  Settings,
  Users,
  X,
} from "lucide-react";
import styles from "./concept.module.css";
import Wordmark from "../../lib/Wordmark";

const timeline = [
  { time: "09:14", title: "Brief received", detail: "3 files attached" },
  { time: "09:16", title: "Research delegated", detail: "Assigned to Marta" },
  { time: "09:21", title: "First draft ready", detail: "4 sections · 812 words" },
];

export default function ConceptPage() {
  const [replying, setReplying] = useState(false);
  const [answered, setAnswered] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);

  function submitReply(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setAnswered(true);
    setReplying(false);
  }

  return (
    <main className={styles.page}>
      <div className={styles.grain} aria-hidden="true" />
      <header className={styles.brandBlock}>
        <a href="/" className={styles.wordmark} aria-label="Arbeiterschaft home">
          <Wordmark />
        </a>
        <p>Work, directed.</p>
      </header>

      <div className={styles.redDisc} aria-hidden="true" />
      <div className={styles.scaffold} aria-hidden="true">
        <i /><i /><i /><i /><i /><i />
      </div>

      <section className={styles.browser} aria-label="Arbeiterschaft task mockup">
        <div className={styles.browserBar}>
          <div className={styles.windowControls} aria-hidden="true"><span /><span /><span /></div>
          <div className={styles.browserLabel}>ARBEITERSCHAFT / TASK 024</div>
          <button className={styles.mobileMenu} onClick={() => setMenuOpen((open) => !open)} aria-label="Toggle navigation" aria-expanded={menuOpen}>
            {menuOpen ? <X size={19} /> : <Menu size={19} />}
          </button>
        </div>

        <div className={styles.appShell}>
          <aside className={`${styles.sidebar} ${menuOpen ? styles.sidebarOpen : ""}`}>
            <div className={styles.appMark}><Bot size={19} strokeWidth={2.5} /><span>AS</span></div>
            <nav aria-label="Concept navigation">
              <a href="#task" className={styles.activeNav}><ListChecks size={18} />Tasks <span>04</span></a>
              <a href="#agents"><Users size={18} />Agents <span>03</span></a>
              <a href="#settings"><Settings size={18} />Settings</a>
            </nav>
            <div className={styles.workerStatus}>
              <span className={styles.statusLight} aria-hidden="true" />
              <div><strong>3 agents working</strong><small>All systems normal</small></div>
            </div>
          </aside>

          <div className={styles.workspace}>
            <header className={styles.utilityBar}>
              <div className={styles.breadcrumb}><span>Tasks</span><b>/</b>Project brief</div>
              <div className={styles.utilityActions}>
                <span className={styles.liveLabel}><i />LIVE</span>
                <button aria-label="Notifications"><Bell size={18} /></button>
                <div className={styles.avatar}>JR</div>
              </div>
            </header>

            <article className={styles.task} id="task">
              <div className={styles.taskHeading}>
                <div>
                  <p className={styles.eyebrow}>TASK 024 · STARTED 9 MIN AGO</p>
                  <h1>Turn meeting notes<br />into a project brief</h1>
                </div>
                <button className={styles.moreButton} aria-label="More task options">•••</button>
              </div>

              <div className={styles.taskMeta}>
                <span className={answered ? styles.resolvedBadge : styles.inputBadge}>
                  {answered ? <Check size={16} /> : <CircleHelp size={16} />}
                  {answered ? "Input received" : "Needs input"}
                </span>
                <span>Owner: You</span>
                <span>Budget: 18% used</span>
              </div>

              <ol className={styles.timeline} aria-label="Task activity">
                {timeline.map((item) => (
                  <li key={item.title}>
                    <span className={styles.timelineDot}><Check size={11} /></span>
                    <time>{item.time}</time>
                    <div><strong>{item.title}</strong><small>{item.detail}</small></div>
                  </li>
                ))}
                <li className={answered ? styles.questionResolved : styles.questionItem}>
                  <span className={styles.questionDot}>{answered ? <Check size={11} /> : "?"}</span>
                  <time>09:23</time>
                  <div className={styles.questionCard}>
                    <p className={styles.agentLabel}>MARTA · MANAGING AGENT</p>
                    <h2>{answered ? "Deadline confirmed" : "What is the deadline for this project?"}</h2>
                    {answered ? (
                      <p className={styles.answerCopy}>Friday, December 11 · added by you</p>
                    ) : replying ? (
                      <form onSubmit={submitReply} className={styles.replyForm}>
                        <label htmlFor="deadline">Your answer</label>
                        <div>
                          <input id="deadline" name="deadline" autoFocus required placeholder="e.g. Friday, December 11" />
                          <button type="submit" aria-label="Send reply"><Send size={17} /></button>
                        </div>
                      </form>
                    ) : (
                      <button className={styles.replyButton} onClick={() => setReplying(true)}>Reply <span>↗</span></button>
                    )}
                  </div>
                </li>
              </ol>
            </article>
          </div>
        </div>
      </section>

      <p className={styles.caption}>AI workforce</p>
      <div className={styles.issueMark}>CONCEPT / 01</div>
    </main>
  );
}
