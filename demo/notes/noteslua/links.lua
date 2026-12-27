-- Links to notes, such as NOTE-12, in the texts of every extension, and a panel with the
-- notes that mention others.
--
-- The product gives the module notes. notes.all() has every note that can be reached now,
-- and notes.having(id) the instances that have a note with that ID. Their extensions are
-- called as the instances, with a panel "notes" whose records are the IDs.

-- A panel that returns too much fails, so what goes past this is left out.
local max_shown, max_bytes = 500, 200000

local mentions = {}
local with_owner = workbench.setting("Say where a note is", true)

local panel = workbench.panel {
	id = "mentions",
	title = "Mentions",
	-- two rings that hold each other
	icon = "M3 12a5.5 5.5 0 0 1 11 0a5.5 5.5 0 0 1 -11 0ZM4.8 12a3.7 3.7 0 0 0 7.4 0a3.7 3.7 0 0 0 -7.4 0Z"
		.. "M10 12a5.5 5.5 0 0 1 11 0a5.5 5.5 0 0 1 -11 0ZM11.8 12a3.7 3.7 0 0 0 7.4 0a3.7 3.7 0 0 0 -7.4 0Z",
	side = "right",
	build = function()
		local texts = { { text = "Notes that mention another one. This text belongs to no instance, so `NOTE-1` in it can mean several: NOTE-1." } }
		local bytes, left_out = 0, 0
		for _, note in ipairs(mentions) do
			local size = #note.text + 100 -- with the title and the owner
			if #texts > max_shown or bytes + size > max_bytes then
				left_out = left_out + 1
			else
				bytes = bytes + size
				local title = with_owner() and note.id .. " in " .. note.instance or note.id
				texts[#texts + 1] = { owner = note.instance, text = "**" .. title .. "**\n\n" .. note.text }
			end
		end
		if left_out > 0 then
			table.insert(texts, 2, { text = "Not shown, because there are too many: " .. left_out })
		end
		return texts
	end,
}

workbench.command { name = "Show mentions", run = function() panel.open("") end }

workbench.link {
	pattern = [[\bNOTE-[0-9]+\b]],
	targets = function(id, owner)
		local targets = {}
		for _, at in ipairs(notes.having(id)) do
			targets[#targets + 1] = {
				extension = at.instance, panel = "notes", record = id,
				label = owner == "" and at.instance or id,
			}
		end
		return targets
	end,
}

workbench.changed(function()
	mentions = {}
	for _, note in ipairs(notes.all()) do
		if note.text:find("NOTE%-%d") then
			mentions[#mentions + 1] = note
		end
	end
	panel.count(#mentions)
end)
