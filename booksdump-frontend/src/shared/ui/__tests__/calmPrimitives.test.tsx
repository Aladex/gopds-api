import React from "react"
import { act, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { toast, Toaster } from "sonner"

import FadingTabPanel from "@/shared/components/FadingTabPanel"
import {
  Dialog,
  DialogContent,
  DialogTitle,
  DialogTrigger,
} from "@/shared/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/shared/ui/dropdown-menu"
import { BouncingDots } from "@/shared/ui/bouncing-dots"
import { Progress } from "@/shared/ui/progress"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/shared/ui/select"
import { Tabs, TabsList, TabsTrigger } from "@/shared/ui/tabs"
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/shared/ui/tooltip"

beforeAll(() => {
  Element.prototype.setPointerCapture ??= () => {}
  Element.prototype.releasePointerCapture ??= () => {}
  Element.prototype.hasPointerCapture ??= () => false
})

beforeEach(() => {
  document.documentElement.setAttribute("data-calm", "")
})

afterEach(() => {
  toast.dismiss()
  document.documentElement.removeAttribute("data-calm")
})

it("opens, closes and unmounts a dialog without transition events", async () => {
  render(
    <Dialog>
      <DialogTrigger>open</DialogTrigger>
      <DialogContent>
        <DialogTitle>calm dialog</DialogTitle>
      </DialogContent>
    </Dialog>,
  )

  await userEvent.click(screen.getByRole("button", { name: "open" }))
  expect(await screen.findByRole("dialog")).toBeInTheDocument()
  await userEvent.keyboard("{Escape}")
  await waitFor(() =>
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
  )
})

it("opens, closes and unmounts a dropdown without transition events", async () => {
  render(
    <DropdownMenu>
      <DropdownMenuTrigger>menu</DropdownMenuTrigger>
      <DropdownMenuContent>
        <DropdownMenuItem>item</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>,
  )

  await userEvent.click(screen.getByRole("button", { name: "menu" }))
  expect(await screen.findByRole("menu")).toBeInTheDocument()
  await userEvent.keyboard("{Escape}")
  await waitFor(() =>
    expect(screen.queryByRole("menu")).not.toBeInTheDocument(),
  )
})

it("opens, closes and unmounts a select without transition events", async () => {
  render(
    <Select>
      <SelectTrigger>
        <SelectValue placeholder="choose" />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="one">one</SelectItem>
      </SelectContent>
    </Select>,
  )

  await userEvent.click(screen.getByRole("combobox"))
  expect(await screen.findByRole("listbox")).toBeInTheDocument()
  await userEvent.keyboard("{Escape}")
  await waitFor(() =>
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument(),
  )
})

it("shows and removes a tooltip without transition events", async () => {
  render(
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger>hint</TooltipTrigger>
        <TooltipContent>explanation</TooltipContent>
      </Tooltip>
    </TooltipProvider>,
  )

  await userEvent.hover(screen.getByRole("button", { name: "hint" }))
  expect(await screen.findByRole("tooltip")).toBeInTheDocument()
  await userEvent.keyboard("{Escape}")
  await waitFor(() =>
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument(),
  )
})

function TabSwitch() {
  const [tab, setTab] = React.useState("one")
  return (
    <Tabs value={tab} onValueChange={setTab}>
      <TabsList>
        <TabsTrigger value="one">one</TabsTrigger>
        <TabsTrigger value="two">two</TabsTrigger>
      </TabsList>
      <FadingTabPanel value="one" active={tab === "one"}>
        first panel
      </FadingTabPanel>
      <FadingTabPanel value="two" active={tab === "two"}>
        second panel
      </FadingTabPanel>
    </Tabs>
  )
}

it("swaps tabs immediately and unmounts cleanly", async () => {
  const { unmount } = render(<TabSwitch />)
  await userEvent.click(screen.getByRole("tab", { name: "two" }))

  expect(
    screen.getByText("second panel").closest('[data-slot="tabs-content"]'),
  ).toHaveAttribute("data-state", "active")
  expect(
    screen.getByText("first panel").closest('[data-slot="tabs-content"]'),
  ).toHaveAttribute("inert")
  unmount()
  expect(screen.queryByText("second panel")).not.toBeInTheDocument()
})

it("shows and dismisses a toast without transition events", async () => {
  render(<Toaster />)
  act(() => {
    toast("working")
  })
  expect(await screen.findByText("working")).toBeInTheDocument()

  act(() => toast.dismiss())
  await waitFor(() =>
    expect(screen.queryByText("working")).not.toBeInTheDocument(),
  )
})

it("keeps indeterminate loading marks mounted and legible", () => {
  const { container } = render(
    <>
      <Progress data-testid="progress" />
      <BouncingDots data-testid="dots" />
    </>,
  )

  expect(screen.getByTestId("progress")).toHaveAttribute(
    "data-state",
    "indeterminate",
  )
  expect(
    container.querySelector('[data-slot="progress-indicator"]'),
  ).not.toBeNull()
  expect(screen.getByTestId("dots").children).toHaveLength(3)
})
